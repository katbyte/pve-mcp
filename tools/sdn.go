package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The software-defined network: zones, the virtual networks (vnets) in them that guests' cards go on, and the subnets of addresses on each. A change
// to any of them waits until sdn_apply puts it on the nodes.

// sdnName is a name PVE takes for a zone or a vnet: lower-case letters and digits, eight at most, starting with a letter.
var sdnName = regexp.MustCompile(`^[a-z][a-z0-9]{1,7}$`)

// sdnNodeStatus is how a zone is on one node once applied.
type sdnNodeStatus struct {
	Node   string `json:"node"`
	Status string `json:"status" jsonschema:"ok once it is up there; available, pending or error otherwise"`
}

// sdnSubnetRow is a subnet of a vnet: a range of addresses, and how they are handed out.
type sdnSubnetRow struct {
	Subnet   string            `json:"subnet"          jsonschema:"its addresses, as CIDR: 10.0.0.0/24"`
	State    string            `json:"state,omitempty" jsonschema:"new, changed or deleted while the change waits for sdn_apply; absent once applied"`
	Settings map[string]string `json:"settings"        jsonschema:"its other settings by PVE's names, as they are to be once applied: gateway, snat, dhcp-range and the like"`
}

// sdnVnetRow is a virtual network, which a guest's network card goes on by its name, as on a bridge.
type sdnVnetRow struct {
	Vnet     string            `json:"vnet"            jsonschema:"its name, which a guest's network card takes as its bridge"`
	State    string            `json:"state,omitempty" jsonschema:"new, changed or deleted while the change waits for sdn_apply; absent once applied"`
	Settings map[string]string `json:"settings"        jsonschema:"its other settings by PVE's names, as they are to be once applied: tag, alias, vlanaware and the like"`
	Subnets  []sdnSubnetRow    `json:"subnets"         jsonschema:"its subnets, by their addresses"`
}

// sdnZoneRow is a zone: a kind of network the vnets in it share, and the nodes it is on.
type sdnZoneRow struct {
	Zone     string            `json:"zone"            jsonschema:"its name"`
	Type     string            `json:"type"            jsonschema:"simple, vlan, qinq, vxlan, evpn, or another kind PVE has"`
	State    string            `json:"state,omitempty" jsonschema:"new, changed or deleted while the change waits for sdn_apply; absent once applied"`
	Settings map[string]string `json:"settings"        jsonschema:"its other settings by PVE's names, as they are to be once applied: bridge, nodes, mtu and the like"`
	Status   []sdnNodeStatus   `json:"status"          jsonschema:"how it is on each node it has been applied to"`
	Vnets    []sdnVnetRow      `json:"vnets"           jsonschema:"the vnets in it, by name"`
}

// pendingView is an entry PVE lists with what waits to be applied: its state, and its settings as they are to be once applied, without those that
// name it, which the row says on its own.
func pendingView(raw map[string]json.RawMessage, naming ...string) (state string, settings map[string]string) {
	s := settingsOf(raw)
	state = s["state"]

	var pending map[string]json.RawMessage
	if json.Unmarshal(raw["pending"], &pending) == nil {
		for k, v := range pending {
			if t := settingText(v); t == "deleted" {
				delete(s, k)
			} else {
				s[k] = t
			}
		}
	}
	for _, k := range append([]string{"state", "pending", "digest", "type"}, naming...) {
		delete(s, k)
	}

	return state, s
}

// pendingText is one setting of an entry PVE lists with what waits to be applied: as it is, or as it is to be for one not applied yet, which has
// little more than its name and kind outside what waits.
func pendingText(raw map[string]json.RawMessage, key string) string {
	if t := text(raw[key]); t != "" {
		return t
	}
	var pending map[string]json.RawMessage
	_ = json.Unmarshal(raw["pending"], &pending)

	return text(pending[key])
}

// subnetID is a subnet's id as PVE keeps it, by its zone and its addresses: zone1-10.0.0.0-24.
func subnetID(zone string, cidr netip.Prefix) string {
	return zone + "-" + cidr.Addr().String() + "-" + strconv.Itoa(cidr.Bits())
}

// subnetCIDR is the addresses a subnet's id names, zone1-10.0.0.0-24 being 10.0.0.0/24.
func subnetCIDR(id string) string {
	_, rest, _ := strings.Cut(id, "-")
	if addr, bits, ok := strings.CutLast(rest, "-"); ok {
		return addr + "/" + bits
	}

	return rest
}

// sdnRows are the zones with their vnets and subnets, and how each zone is on the nodes, by name.
func sdnRows(ctx context.Context, r *registry) ([]sdnZoneRow, error) {
	pending := true
	var zones, vnets []map[string]json.RawMessage
	if _, err := r.pve.GetClusterSdnZones(client.AnswerInto(ctx, &zones), pve.GetClusterSdnZonesOptions{Pending: &pending}); err != nil {
		return nil, fmt.Errorf("listing the network zones: %w", err)
	}
	if _, err := r.pve.GetClusterSdnVnets(client.AnswerInto(ctx, &vnets), pve.GetClusterSdnVnetsOptions{Pending: &pending}); err != nil {
		return nil, fmt.Errorf("listing the vnets: %w", err)
	}
	// PVE 9 lists a zone on a node as a network of the kind zone, which asking for sdn leaves out, so every resource is read
	status, err := r.pve.GetClusterResources(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading how the zones are on the nodes: %w", err)
	}

	rows := make([]sdnZoneRow, 0, len(zones))
	for _, z := range zones {
		row := sdnZoneRow{Zone: text(z["zone"]), Type: text(z["type"]), Status: []sdnNodeStatus{}, Vnets: []sdnVnetRow{}}
		row.State, row.Settings = pendingView(z, "zone")
		for _, s := range status.Answer {
			if (s.Type == "sdn" && s.Sdn == row.Zone) || (s.Type == "network" && s.Network == row.Zone && cmp.Or(s.NetworkType, "zone") == "zone") {
				row.Status = append(row.Status, sdnNodeStatus{Node: s.Node, Status: s.Status})
			}
		}
		sortedBy(row.Status, func(s sdnNodeStatus) string { return s.Node })
		rows = append(rows, row)
	}

	for _, v := range vnets {
		vnet := sdnVnetRow{Vnet: text(v["vnet"]), Subnets: []sdnSubnetRow{}}
		vnet.State, vnet.Settings = pendingView(v, "vnet", "zone")
		var subnets []map[string]json.RawMessage
		if _, err := r.pve.GetClusterSdnVnetsByVnetSubnets(client.AnswerInto(ctx, &subnets), vnet.Vnet, pve.GetClusterSdnVnetsByVnetSubnetsOptions{Pending: &pending}); err != nil {
			return nil, fmt.Errorf("listing the subnets of %s: %w", vnet.Vnet, err)
		}
		for _, s := range subnets {
			subnet := sdnSubnetRow{Subnet: subnetCIDR(text(s["subnet"]))}
			subnet.State, subnet.Settings = pendingView(s, "subnet", "vnet", "zone", "cidr", "network", "mask")
			vnet.Subnets = append(vnet.Subnets, subnet)
		}
		sortedBy(vnet.Subnets, func(s sdnSubnetRow) string { return s.Subnet })

		if i := slices.IndexFunc(rows, func(z sdnZoneRow) bool { return z.Zone == pendingText(v, "zone") }); i >= 0 {
			rows[i].Vnets = append(rows[i].Vnets, vnet)
		}
	}
	for i := range rows {
		sortedBy(rows[i].Vnets, func(v sdnVnetRow) string { return v.Vnet })
	}
	sortedBy(rows, func(z sdnZoneRow) string { return z.Zone })

	return rows, nil
}

// waiting is each change that waits to be applied, said as "the zone lab (new)".
func waiting(zones []sdnZoneRow) []string {
	out := []string{}
	for _, z := range zones {
		if z.State != "" {
			out = append(out, fmt.Sprintf("the zone %s (%s)", z.Zone, z.State))
		}
		for _, v := range z.Vnets {
			if v.State != "" {
				out = append(out, fmt.Sprintf("the vnet %s (%s)", v.Vnet, v.State))
			}
			for _, s := range v.Subnets {
				if s.State != "" {
					out = append(out, fmt.Sprintf("the subnet %s of %s (%s)", s.Subnet, v.Vnet, s.State))
				}
			}
		}
	}

	return out
}

// sdnConfig is one zone's, vnet's or subnet's settings as set, applied or not, by PVE's names, read whole; none when there is no such one.
func sdnConfig(ctx context.Context, r *registry, path string) (map[string]string, error) {
	var raw map[string]json.RawMessage
	err := readCall(ctx, r.pve, path, &raw)
	switch {
	case client.IsNotFound(err), err != nil && (strings.Contains(err.Error(), "does not exist") || strings.Contains(err.Error(), "could not find")):
		return nil, nil //nolint:nilnil // there is none, and nothing is wrong
	case err != nil:
		return nil, err
	case raw == nil:
		return nil, nil //nolint:nilnil // there is none, and nothing is wrong
	}

	return settingsOf(raw), nil
}

// zoneOf is the zone a vnet is in, and an error saying the vnets there are when there is no such vnet.
func zoneOf(ctx context.Context, r *registry, vnet string) (string, error) {
	res, err := r.pve.GetClusterSdnVnets(ctx)
	if err != nil {
		return "", fmt.Errorf("listing the vnets: %w", err)
	}
	names := []string{}
	for _, v := range res.Answer {
		if v.Vnet == vnet {
			return v.Zone, nil
		}
		names = append(names, v.Vnet)
	}
	slices.Sort(names)

	return "", fmt.Errorf("there is no vnet %q: there are %s", vnet, cmp.Or(strings.Join(names, ", "), "none"))
}

// sdnOut is what a tool that changes the network answers: the change, and the zones as they are to be.
type sdnOut struct {
	changed
	Zones []sdnZoneRow `json:"zones,omitempty" jsonschema:"every zone as it is to be once applied; none on a dry run"`
}

// answered fills in the zones as they are now, and says the change waits to be applied.
func (o *sdnOut) answered(ctx context.Context, r *registry) error {
	zones, err := sdnRows(ctx, r)
	o.Zones = zones
	o.noted("it waits until sdn_apply puts it on the nodes")

	return err
}

// sdnBody is settings to send with the lists among them as lists: PVE takes a list only as one.
func sdnBody(send map[string]string, lists ...string) map[string]any {
	body := make(map[string]any, len(send))
	for k, v := range send {
		body[k] = v
		if slices.Contains(lists, k) {
			body[k] = strings.Split(v, ";")
		}
	}

	return body
}

func registerSDNTools(r *registry) {
	type sdnListOut struct {
		Zones []sdnZoneRow `json:"zones" jsonschema:"each zone, with its vnets and their subnets, by name"`
		sdnParts
		Waiting []string `json:"waiting"        jsonschema:"each change made that is not on the nodes yet, in every zone and part, which sdn_apply puts there"`
		Note    string   `json:"note,omitempty" jsonschema:"what is to be done, when something is"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "sdn_list",
		Description: "List the software-defined network: each zone with its kind and how it is on each node, the vnets in it that guests' cards go on and their subnets, its controllers, IPAMs, DNS servers, fabrics, prefix lists and route maps, and each change that waits for sdn_apply.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpregistry.PageIn) (*mcp.CallToolResult, sdnListOut, error) {
		out := sdnListOut{}
		zones, err := sdnRows(ctx, r)
		if err != nil {
			return nil, out, err
		}
		if out.sdnParts, err = readSDNParts(ctx, r); err != nil {
			return nil, out, err
		}
		out.Waiting = append(waiting(zones), out.waiting()...)
		out.Zones, out.PageOut = mcpregistry.Page(zones, in)
		if len(out.Waiting) > 0 {
			out.Note = fmt.Sprintf("%d changes wait to be put on the nodes: sdn_apply applies them, and sdn_rollback throws them away", len(out.Waiting))
		}

		return nil, out, nil
	})

	registerSDNZones(r)
	registerSDNVnets(r)
	registerSDNSubnets(r)
	registerSDNParts(r)
	registerSDNStatus(r)

	type sdnApplyIn struct {
		Wait   int  `json:"wait,omitempty"    jsonschema:"seconds to wait for every node to be done, at most 600; 120 unless given"`
		DryRun bool `json:"dry_run,omitempty" jsonschema:"say what would be applied, and what it would change on each node, and apply nothing"`
	}
	type sdnApplyOut struct {
		changed
		Preview []sdnPreview `json:"preview,omitempty" jsonschema:"on a dry run, what applying would change on each node that is up, or why PVE would refuse it there"`
		Task    *taskRow     `json:"task,omitempty"    jsonschema:"the task that applied it, which task_get and task_log follow"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "sdn_apply",
		Description: "Put the changes made to the software-defined network on every node: each node's networks and routing are reloaded with its parts as they are now set. A dry run shows what would change on each node. Nothing waiting is nothing done.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnApplyIn) (*mcp.CallToolResult, sdnApplyOut, error) {
		out := sdnApplyOut{Changes: []string{}, DryRun: in.DryRun}
		todo, err := everyWaiting(ctx, r)
		if err != nil {
			return nil, out, err
		}
		if len(todo) == 0 {
			out.noted("nothing needed doing: every change to the network is on the nodes already")

			return nil, out, nil
		}

		for _, change := range todo {
			out.did("would apply %s", "applied %s", change)
		}
		if in.DryRun {
			out.Preview, err = sdnPreviews(ctx, r)
			for _, p := range out.Preview {
				if p.Refused != "" {
					out.noted("PVE would refuse it on %s: %s", p.Node, p.Refused)
				}
			}

			return nil, out, err
		}
		res, err := r.pve.PutClusterSdn(ctx, pve.PutClusterSdnRequest{})
		if err != nil {
			return nil, out, fmt.Errorf("applying the network's changes: %w", err)
		}
		out.Task, err = followTask(ctx, r, res.Answer, "applying the network's changes", in.Wait, 2*time.Minute)
		out.stillRunning(out.Task)

		return nil, out, err
	})
}

func registerSDNZones(r *registry) {
	type sdnZoneCreateIn struct {
		Zone     string            `json:"zone"               jsonschema:"its name: lower-case letters and digits, eight at most, starting with a letter"`
		Type     string            `json:"type"               jsonschema:"simple for a network inside each node, vlan or qinq for one tagged on a bridge, vxlan or evpn for one across nodes over their own network"`
		Bridge   string            `json:"bridge,omitempty"   jsonschema:"for vlan and qinq, the bridge on each node it is tagged on: vmbr0"`
		Nodes    []string          `json:"nodes,omitempty"    jsonschema:"the nodes it is on; every node unless given"`
		MTU      int64             `json:"mtu,omitempty"      jsonschema:"the largest packet its networks carry"`
		Settings map[string]string `json:"settings,omitempty" jsonschema:"any other settings by PVE's names: {\"tag\": \"10\", \"peers\": \"192.0.2.11,192.0.2.12\", \"ipam\": \"pve\", \"dhcp\": \"dnsmasq\"}"`
		DryRun   bool              `json:"dry_run,omitempty"  jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "sdn_zone_create",
		Description: "Make a zone of the software-defined network, the kind of network its vnets share: simple, vlan, qinq, vxlan or evpn. It is on the nodes once sdn_apply. A zone of that name already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnZoneCreateIn) (*mcp.CallToolResult, sdnOut, error) {
		out := sdnOut{Changes: []string{}, DryRun: in.DryRun}
		if !sdnName.MatchString(in.Zone) {
			return nil, out, fmt.Errorf("%q is not a zone name PVE takes: lower-case letters and digits, two to eight, starting with a letter", in.Zone)
		}
		if in.Type == "" {
			return nil, out, errors.New("type is required: simple, vlan, qinq, vxlan or evpn")
		}
		given := map[string]string{"zone": in.Zone, "type": in.Type}
		if in.Bridge != "" {
			given["bridge"] = in.Bridge
		}
		if len(in.Nodes) > 0 {
			given["nodes"] = strings.Join(in.Nodes, ",")
		}
		if in.MTU > 0 {
			given["mtu"] = strconv.FormatInt(in.MTU, 10)
		}
		settings, err := merged(in.Settings, given)
		if err != nil {
			return nil, out, err
		}

		have, err := sdnConfig(ctx, r, "/cluster/sdn/zones/"+url.PathEscape(in.Zone))
		if err != nil {
			return nil, out, err
		}
		if have != nil {
			out.noted("nothing needed doing: the zone %s is already there, and sdn_zone_update changes it", in.Zone)
			out.Zones, err = sdnRows(ctx, r)

			return nil, out, err
		}

		out.did("would make the %s zone %s, with %s", "made the %s zone %s, with %s", in.Type, in.Zone, settingsSaid(settings))
		if in.DryRun {
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/sdn/zones", settings, nil); err != nil {
			return nil, out, fmt.Errorf("making the zone %s: %w", in.Zone, err)
		}

		err = out.answered(ctx, r)

		return nil, out, err
	})

	type sdnZoneUpdateIn struct {
		Zone     string            `json:"zone"               jsonschema:"the zone's name, as sdn_list gives it"`
		Settings map[string]string `json:"settings,omitempty" jsonschema:"the settings to set, by PVE's names, as sdn_list gives them: {\"nodes\": \"pve1,pve2\", \"mtu\": \"1450\"}"`
		Remove   []string          `json:"remove,omitempty"   jsonschema:"settings to take away, by name"`
		DryRun   bool              `json:"dry_run,omitempty"  jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "sdn_zone_update",
		Description: "Change a zone of the software-defined network by PVE's names for its settings: the nodes it is on, its bridge, MTU and the rest. Each change is said with what it was, and is on the nodes once sdn_apply.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnZoneUpdateIn) (*mcp.CallToolResult, sdnOut, error) {
		return sdnUpdate(ctx, r, "zone "+in.Zone, "/cluster/sdn/zones/"+url.PathEscape(in.Zone), in.Settings, in.Remove, in.DryRun)
	})

	type sdnZoneDeleteIn struct {
		Zone    string `json:"zone"              jsonschema:"the zone's name, as sdn_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "sdn_zone_delete",
		Description: "Remove a zone of the software-defined network that holds no vnet; it goes from the nodes once sdn_apply. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnZoneDeleteIn) (*mcp.CallToolResult, sdnDeleteOut, error) {
		out := sdnDeleteOut{Name: in.Zone}
		have, err := sdnConfig(ctx, r, "/cluster/sdn/zones/"+url.PathEscape(in.Zone))
		switch {
		case err != nil:
			return nil, out, err
		case have == nil:
			return nil, out, fmt.Errorf("there is no zone %q: sdn_list lists them", in.Zone)
		}
		vnets, err := r.pve.GetClusterSdnVnets(ctx)
		if err != nil {
			return nil, out, fmt.Errorf("listing the vnets: %w", err)
		}
		held := []string{}
		for _, v := range vnets.Answer {
			if v.Zone == in.Zone {
				held = append(held, v.Vnet)
			}
		}
		if len(held) > 0 {
			slices.Sort(held)

			return nil, out, fmt.Errorf("the zone %s holds the vnets %s, and only an empty zone is removed: sdn_vnet_delete removes them", in.Zone, strings.Join(held, ", "))
		}

		out.goes("the %s zone %s, from the nodes once sdn_apply", have["type"], in.Zone)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if _, err := r.pve.DeleteClusterSdnZonesByZone(ctx, out.Name); err != nil {
			return nil, out, fmt.Errorf("removing the zone %s: %w", out.Name, err)
		}
		out.done()
		out.Note = "it goes from the nodes once sdn_apply"

		return nil, out, nil
	})
}

// sdnDeleteOut is what a tool that removes a part of the network answers.
type sdnDeleteOut struct {
	removal
	Name string `json:"name" jsonschema:"what was named to remove"`
}

// sdnUpdate changes a zone's, vnet's or subnet's settings by what differs from those set, with the lists among them sent as lists.
func sdnUpdate(ctx context.Context, r *registry, what, path string, settings map[string]string, remove []string, dryRun bool, lists ...string) (*mcp.CallToolResult, sdnOut, error) {
	out := sdnOut{Changes: []string{}, DryRun: dryRun}
	given, err := merged(settings, nil)
	if err != nil {
		return nil, out, err
	}
	if len(given) == 0 && len(remove) == 0 {
		return nil, out, errors.New("give settings to set or remove to take away")
	}
	have, err := sdnConfig(ctx, r, path)
	switch {
	case err != nil:
		return nil, out, err
	case have == nil:
		return nil, out, fmt.Errorf("there is no %s: sdn_list lists what there is", what)
	}

	send, err := out.changesTo(have, given, remove)
	if err != nil {
		return nil, out, err
	}
	if len(send) == 0 {
		out.noted("nothing needed doing: the %s is already as asked", what)
		out.Zones, err = sdnRows(ctx, r)

		return nil, out, err
	}
	if dryRun {
		return nil, out, nil
	}
	withDigest(send, have)
	if err := settingsCall(ctx, r.pve, http.MethodPut, path, sdnBody(send, lists...), nil); err != nil {
		return nil, out, fmt.Errorf("changing the %s: %w", what, err)
	}

	err = out.answered(ctx, r)

	return nil, out, err
}

func registerSDNVnets(r *registry) {
	type sdnVnetCreateIn struct {
		Vnet      string            `json:"vnet"                 jsonschema:"its name, which a guest's network card takes as its bridge: lower-case letters and digits, eight at most, starting with a letter"`
		Zone      string            `json:"zone"                 jsonschema:"the zone it is in, as sdn_list gives it"`
		Tag       int64             `json:"tag,omitempty"        jsonschema:"in a vlan or qinq zone, its VLAN tag; in a vxlan or evpn zone, its VXLAN id"`
		Alias     string            `json:"alias,omitempty"      jsonschema:"a longer name for people"`
		VlanAware *bool             `json:"vlan_aware,omitempty" jsonschema:"let guests on it tag their own VLANs"`
		Settings  map[string]string `json:"settings,omitempty"   jsonschema:"any other settings by PVE's names: {\"isolate-ports\": \"1\"}"`
		DryRun    bool              `json:"dry_run,omitempty"    jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "sdn_vnet_create",
		Description: "Make a vnet in a zone of the software-defined network: a network a guest's card goes on by its name, as on a bridge. It is on the nodes once sdn_apply. A vnet of that name already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnVnetCreateIn) (*mcp.CallToolResult, sdnOut, error) {
		out := sdnOut{Changes: []string{}, DryRun: in.DryRun}
		if !sdnName.MatchString(in.Vnet) {
			return nil, out, fmt.Errorf("%q is not a vnet name PVE takes: lower-case letters and digits, two to eight, starting with a letter", in.Vnet)
		}
		zone, err := sdnConfig(ctx, r, "/cluster/sdn/zones/"+url.PathEscape(in.Zone))
		switch {
		case err != nil:
			return nil, out, err
		case zone == nil:
			return nil, out, fmt.Errorf("there is no zone %q: sdn_zone_create makes one", in.Zone)
		}
		given := map[string]string{"vnet": in.Vnet, "zone": in.Zone}
		if in.Tag > 0 {
			given["tag"] = strconv.FormatInt(in.Tag, 10)
		}
		if in.Alias != "" {
			given["alias"] = in.Alias
		}
		if in.VlanAware != nil {
			given["vlanaware"] = flagText(*in.VlanAware)
		}
		settings, err := merged(in.Settings, given)
		if err != nil {
			return nil, out, err
		}

		have, err := sdnConfig(ctx, r, "/cluster/sdn/vnets/"+url.PathEscape(in.Vnet))
		if err != nil {
			return nil, out, err
		}
		if have != nil {
			out.noted("nothing needed doing: the vnet %s is already there, in the zone %s, and sdn_vnet_update changes it", in.Vnet, have["zone"])
			out.Zones, err = sdnRows(ctx, r)

			return nil, out, err
		}

		out.did("would make the vnet %s in the zone %s, with %s", "made the vnet %s in the zone %s, with %s", in.Vnet, in.Zone, settingsSaid(settings))
		if in.DryRun {
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/sdn/vnets", settings, nil); err != nil {
			return nil, out, fmt.Errorf("making the vnet %s: %w", in.Vnet, err)
		}

		err = out.answered(ctx, r)

		return nil, out, err
	})

	type sdnVnetUpdateIn struct {
		Vnet     string            `json:"vnet"               jsonschema:"the vnet's name, as sdn_list gives it"`
		Settings map[string]string `json:"settings,omitempty" jsonschema:"the settings to set, by PVE's names, as sdn_list gives them: {\"tag\": \"20\", \"alias\": \"lab network\"}"`
		Remove   []string          `json:"remove,omitempty"   jsonschema:"settings to take away, by name"`
		DryRun   bool              `json:"dry_run,omitempty"  jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "sdn_vnet_update",
		Description: "Change a vnet of the software-defined network by PVE's names for its settings: its tag, alias, and whether guests may tag their own VLANs. Each change is said with what it was, and is on the nodes once sdn_apply.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnVnetUpdateIn) (*mcp.CallToolResult, sdnOut, error) {
		return sdnUpdate(ctx, r, "vnet "+in.Vnet, "/cluster/sdn/vnets/"+url.PathEscape(in.Vnet), in.Settings, in.Remove, in.DryRun)
	})

	type sdnVnetDeleteIn struct {
		Vnet    string `json:"vnet"              jsonschema:"the vnet's name, as sdn_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "sdn_vnet_delete",
		Description: "Remove a vnet of the software-defined network that has no subnet; it goes from the nodes once sdn_apply, and a guest's card on it loses that network. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnVnetDeleteIn) (*mcp.CallToolResult, sdnDeleteOut, error) {
		out := sdnDeleteOut{Name: in.Vnet}
		zone, err := zoneOf(ctx, r, in.Vnet)
		if err != nil {
			return nil, out, err
		}
		res, err := r.pve.GetClusterSdnVnetsByVnetSubnets(ctx, in.Vnet)
		if err != nil {
			return nil, out, fmt.Errorf("listing the subnets of %s: %w", in.Vnet, err)
		}
		if len(res.Answer) > 0 {
			cidrs := make([]string, 0, len(res.Answer))
			for _, s := range res.Answer {
				cidrs = append(cidrs, subnetCIDR(fmt.Sprint(s["subnet"])))
			}
			slices.Sort(cidrs)

			return nil, out, fmt.Errorf("the vnet %s has the subnets %s, and only a vnet with none is removed: sdn_subnet_delete removes them", in.Vnet, strings.Join(cidrs, ", "))
		}

		out.goes("the vnet %s in the zone %s, from the nodes once sdn_apply; a guest's network card on it loses that network", in.Vnet, zone)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if _, err := r.pve.DeleteClusterSdnVnetsByVnet(ctx, in.Vnet); err != nil {
			return nil, out, fmt.Errorf("removing the vnet %s: %w", in.Vnet, err)
		}
		out.done()
		out.Note = "it goes from the nodes once sdn_apply"

		return nil, out, nil
	})
}

// subnetOf is the addresses asked for as PVE takes them, and the id PVE keeps a subnet of them in the vnet's zone under.
func subnetOf(ctx context.Context, r *registry, vnet, cidr string) (netip.Prefix, string, error) {
	prefix, err := netip.ParsePrefix(strings.TrimSpace(cidr))
	if err != nil {
		return netip.Prefix{}, "", fmt.Errorf("subnet %q is not addresses written as CIDR, such as 10.0.0.0/24", cidr)
	}
	if prefix != prefix.Masked() {
		return netip.Prefix{}, "", fmt.Errorf("subnet %s is not where its addresses start: %s is", prefix, prefix.Masked())
	}
	zone, err := zoneOf(ctx, r, vnet)
	if err != nil {
		return netip.Prefix{}, "", err
	}

	return prefix, subnetID(zone, prefix), nil
}

// dhcpRanges are ranges of addresses, each written first-last, as PVE takes them, each inside the subnet.
func dhcpRanges(prefix netip.Prefix, ranges []string) (string, error) {
	out := make([]string, 0, len(ranges))
	for _, given := range ranges {
		first, last, ok := strings.Cut(strings.TrimSpace(given), "-")
		start, err1 := netip.ParseAddr(strings.TrimSpace(first))
		end, err2 := netip.ParseAddr(strings.TrimSpace(last))
		switch {
		case !ok || err1 != nil || err2 != nil:
			return "", fmt.Errorf("dhcp range %q is not two addresses, first-last: 10.0.0.100-10.0.0.199", given)
		case !prefix.Contains(start) || !prefix.Contains(end):
			return "", fmt.Errorf("dhcp range %s is not inside %s", given, prefix)
		case end.Less(start):
			return "", fmt.Errorf("dhcp range %s ends before it starts", given)
		}
		// as PVE writes it back, so one set again reads as no change
		out = append(out, "end-address="+end.String()+",start-address="+start.String())
	}

	return strings.Join(out, ";"), nil
}

func registerSDNSubnets(r *registry) {
	type sdnSubnetCreateIn struct {
		Vnet       string            `json:"vnet"                  jsonschema:"the vnet it is on, as sdn_list gives it"`
		Subnet     string            `json:"subnet"                jsonschema:"its addresses, as CIDR: 10.0.0.0/24"`
		Gateway    string            `json:"gateway,omitempty"     jsonschema:"the address guests on it send to for the rest of the world, which the node takes in a simple zone: 10.0.0.1"`
		SNAT       *bool             `json:"snat,omitempty"        jsonschema:"in a simple or evpn zone, have the node pass guests' traffic out as its own"`
		DHCPRanges []string          `json:"dhcp_ranges,omitempty" jsonschema:"in a zone with dhcp, the ranges of addresses handed out, each first-last: [\"10.0.0.100-10.0.0.199\"]"`
		Settings   map[string]string `json:"settings,omitempty"    jsonschema:"any other settings by PVE's names: {\"dnszoneprefix\": \"lab\", \"dhcp-dns-server\": \"10.0.0.1\"}"`
		DryRun     bool              `json:"dry_run,omitempty"     jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "sdn_subnet_create",
		Description: "Give a vnet of the software-defined network a subnet: its addresses, the gateway, whether the node passes guests' traffic out as its own, and the ranges handed out by DHCP. It is on the nodes once sdn_apply. The same subnet already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnSubnetCreateIn) (*mcp.CallToolResult, sdnOut, error) {
		out := sdnOut{Changes: []string{}, DryRun: in.DryRun}
		prefix, id, err := subnetOf(ctx, r, in.Vnet, in.Subnet)
		if err != nil {
			return nil, out, err
		}
		given := map[string]string{"subnet": prefix.String(), "type": "subnet"}
		if in.Gateway != "" {
			gw, gwErr := netip.ParseAddr(strings.TrimSpace(in.Gateway))
			if gwErr != nil || !prefix.Contains(gw) {
				return nil, out, fmt.Errorf("gateway %q is not an address inside %s", in.Gateway, prefix)
			}
			given["gateway"] = gw.String()
		}
		if in.SNAT != nil {
			given["snat"] = flagText(*in.SNAT)
		}
		if len(in.DHCPRanges) > 0 {
			if given["dhcp-range"], err = dhcpRanges(prefix, in.DHCPRanges); err != nil {
				return nil, out, err
			}
		}
		settings, err := merged(in.Settings, given)
		if err != nil {
			return nil, out, err
		}

		have, err := sdnConfig(ctx, r, "/cluster/sdn/vnets/"+url.PathEscape(in.Vnet)+"/subnets/"+url.PathEscape(id))
		if err != nil {
			return nil, out, err
		}
		if have != nil {
			out.noted("nothing needed doing: %s already has the subnet %s, and sdn_subnet_update changes it", in.Vnet, prefix)
			out.Zones, err = sdnRows(ctx, r)

			return nil, out, err
		}

		out.did("would give the vnet %s the subnet %s, with %s", "gave the vnet %s the subnet %s, with %s", in.Vnet, prefix, settingsSaid(settings))
		if in.DryRun {
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/sdn/vnets/"+url.PathEscape(in.Vnet)+"/subnets", sdnBody(settings, "dhcp-range"), nil); err != nil {
			return nil, out, fmt.Errorf("giving %s the subnet %s: %w", in.Vnet, prefix, err)
		}

		err = out.answered(ctx, r)

		return nil, out, err
	})

	type sdnSubnetUpdateIn struct {
		Vnet       string            `json:"vnet"                  jsonschema:"the vnet it is on, as sdn_list gives it"`
		Subnet     string            `json:"subnet"                jsonschema:"its addresses, as CIDR, as sdn_list gives them"`
		DHCPRanges []string          `json:"dhcp_ranges,omitempty" jsonschema:"the ranges of addresses handed out by DHCP, each first-last, in place of those it has"`
		Settings   map[string]string `json:"settings,omitempty"    jsonschema:"the settings to set, by PVE's names, as sdn_list gives them: {\"gateway\": \"10.0.0.254\", \"snat\": \"1\"}"`
		Remove     []string          `json:"remove,omitempty"      jsonschema:"settings to take away, by name: [\"dhcp-range\"]"`
		DryRun     bool              `json:"dry_run,omitempty"     jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "sdn_subnet_update",
		Description: "Change a subnet of the software-defined network by PVE's names for its settings: the gateway, whether the node passes guests' traffic out as its own, and the ranges handed out by DHCP. Each change is said with what it was, and is on the nodes once sdn_apply.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnSubnetUpdateIn) (*mcp.CallToolResult, sdnOut, error) {
		prefix, id, err := subnetOf(ctx, r, in.Vnet, in.Subnet)
		if err != nil {
			return nil, sdnOut{Changes: []string{}, DryRun: in.DryRun}, err
		}
		settings := maps.Clone(in.Settings)
		if len(in.DHCPRanges) > 0 {
			if settings == nil {
				settings = map[string]string{}
			}
			if settings["dhcp-range"], err = dhcpRanges(prefix, in.DHCPRanges); err != nil {
				return nil, sdnOut{Changes: []string{}, DryRun: in.DryRun}, err
			}
		}

		return sdnUpdate(ctx, r, "subnet "+prefix.String()+" of "+in.Vnet, "/cluster/sdn/vnets/"+url.PathEscape(in.Vnet)+"/subnets/"+url.PathEscape(id), settings, in.Remove, in.DryRun, "dhcp-range")
	})

	type sdnSubnetDeleteIn struct {
		Vnet    string `json:"vnet"              jsonschema:"the vnet it is on, as sdn_list gives it"`
		Subnet  string `json:"subnet"            jsonschema:"its addresses, as CIDR, as sdn_list gives them"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "sdn_subnet_delete",
		Description: "Remove a subnet from a vnet of the software-defined network; it goes from the nodes once sdn_apply, with the addresses it handed out. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnSubnetDeleteIn) (*mcp.CallToolResult, sdnDeleteOut, error) {
		out := sdnDeleteOut{Name: in.Subnet}
		prefix, id, err := subnetOf(ctx, r, in.Vnet, in.Subnet)
		if err != nil {
			return nil, out, err
		}
		have, err := sdnConfig(ctx, r, "/cluster/sdn/vnets/"+url.PathEscape(in.Vnet)+"/subnets/"+url.PathEscape(id))
		switch {
		case err != nil:
			return nil, out, err
		case have == nil:
			return nil, out, fmt.Errorf("the vnet %s has no subnet %s: sdn_list lists its subnets", in.Vnet, prefix)
		}

		out.Name = prefix.String()
		out.goes("the subnet %s of the vnet %s, and what it has handed out, from the nodes once sdn_apply", prefix, in.Vnet)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if _, err := r.pve.DeleteClusterSdnVnetsByVnetSubnetsBySubnet(ctx, in.Vnet, id); err != nil {
			return nil, out, fmt.Errorf("removing the subnet %s of %s: %w", prefix, in.Vnet, err)
		}
		out.done()
		out.Note = "it goes from the nodes once sdn_apply"

		return nil, out, nil
	})
}

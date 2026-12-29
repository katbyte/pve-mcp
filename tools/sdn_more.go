package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The software-defined network's fixed addresses, throwing away or holding off its changes, and how it is on each node.

// sdnParts are the parts of the network beside its zones, as they are to be once applied.
type sdnParts struct {
	Controllers []sdnPartRow    `json:"controllers"  jsonschema:"what routes between the nodes for EVPN zones, or out of the cluster, by name"`
	IPAMs       []sdnPartRow    `json:"ipams"        jsonschema:"what keeps the addresses zones hand out, by name"`
	DNS         []sdnPartRow    `json:"dns"          jsonschema:"the DNS servers zones register guests' names with, by name"`
	Fabrics     []sdnPartRow    `json:"fabrics"      jsonschema:"what routes the nodes' own network between them, by name, each with its nodes"`
	PrefixLists []sdnPrefixList `json:"prefix_lists" jsonschema:"the address ranges route maps and fabrics match routes against, by name"`
	RouteMaps   []sdnRouteMap   `json:"route_maps"   jsonschema:"what controllers run routes through, by name, each with its entries"`
}

// readSDNParts reads every part of the network beside its zones.
func readSDNParts(ctx context.Context, r *registry) (sdnParts, error) {
	var p sdnParts
	for _, k := range sdnPartKinds {
		rows, err := sdnPartsOf(ctx, r, k)
		if err != nil {
			return p, err
		}
		switch k.tool {
		case "sdn_controller":
			p.Controllers = rows
		case "sdn_ipam":
			p.IPAMs = rows
		case "sdn_dns":
			p.DNS = rows
		default:
			p.Fabrics = rows
		}
	}

	var err error
	if p.PrefixLists, err = sdnPrefixLists(ctx, r); err != nil {
		return p, err
	}
	p.RouteMaps, err = sdnRouteMaps(ctx, r)

	return p, err
}

// waiting is each change to the parts beside the zones that waits to be applied, said as "the controller evpn1 (new)".
func (p sdnParts) waiting() []string {
	out := []string{}
	for _, c := range p.Controllers {
		if c.State != "" {
			out = append(out, fmt.Sprintf("the controller %s (%s)", c.ID, c.State))
		}
	}
	for _, f := range p.Fabrics {
		if f.State != "" {
			out = append(out, fmt.Sprintf("the fabric %s (%s)", f.ID, f.State))
		}
		for _, n := range f.Nodes {
			if n.State != "" {
				out = append(out, fmt.Sprintf("%s in the fabric %s (%s)", n.Node, f.ID, n.State))
			}
		}
	}
	for _, l := range p.PrefixLists {
		if l.State != "" {
			out = append(out, fmt.Sprintf("the prefix list %s (%s)", l.ID, l.State))
		}
	}
	for _, m := range p.RouteMaps {
		for _, e := range m.Entries {
			if e.State != "" {
				out = append(out, fmt.Sprintf("the entry %d of the route map %s (%s)", e.Order, m.ID, e.State))
			}
		}
	}

	return out
}

// everyWaiting is each change to the network that waits to be applied, its zones' first.
func everyWaiting(ctx context.Context, r *registry) ([]string, error) {
	zones, err := sdnRows(ctx, r)
	if err != nil {
		return nil, err
	}
	parts, err := readSDNParts(ctx, r)
	if err != nil {
		return nil, err
	}

	return append(waiting(zones), parts.waiting()...), nil
}

// sdnPreview is what applying the network would change on one node, as PVE works it out, or why PVE would refuse it there.
type sdnPreview struct {
	Node     string `json:"node"`
	Networks string `json:"networks,omitempty" jsonschema:"the change to the node's network settings, as a diff"`
	Routing  string `json:"routing,omitempty"  jsonschema:"the change to what routes the node's traffic (FRR), as a diff"`
	Refused  string `json:"refused,omitempty"  jsonschema:"why PVE would refuse to apply it on this node, in its words"`
}

// sdnPreviews are what applying the network would change on each node that is up.
func sdnPreviews(ctx context.Context, r *registry) ([]sdnPreview, error) {
	nodes, err := onlineNodes(ctx, r)
	if err != nil {
		return nil, err
	}
	out := make([]sdnPreview, 0, len(nodes))
	for _, node := range nodes {
		res, err := r.pve.GetClusterSdnDryRun(ctx, pve.GetClusterSdnDryRunOptions{Node: node})
		row := sdnPreview{Node: node, Networks: res.InterfacesDiff, Routing: res.FrrDiff}
		if err != nil {
			row.Refused = pveSaid(err)
		}
		out = append(out, row)
	}

	return out, nil
}

// sdnIPRow is an address PVE's own IPAM holds: one a guest's card was handed, one held for a card by its MAC address, or a subnet's gateway.
type sdnIPRow struct {
	Vnet     string `json:"vnet"`
	Zone     string `json:"zone"`
	Subnet   string `json:"subnet"`
	IP       string `json:"ip"`
	MAC      string `json:"mac,omitempty"`
	VMID     int64  `json:"vmid,omitempty"     jsonschema:"the guest it was handed to, when one was"`
	Hostname string `json:"hostname,omitempty"`
	Gateway  bool   `json:"gateway,omitempty"  jsonschema:"whether it is the subnet's gateway"`
}

// sdnIPs are the addresses PVE's own IPAM holds, by vnet and address. PVE lists only those of zones that hand addresses out by DHCP.
func sdnIPs(ctx context.Context, r *registry) ([]sdnIPRow, error) {
	var raw []map[string]json.RawMessage
	if err := readCall(ctx, r.pve, "/cluster/sdn/ipams/pve/status", &raw); err != nil {
		return nil, fmt.Errorf("listing the addresses PVE's IPAM holds: %w", err)
	}
	rows := make([]sdnIPRow, 0, len(raw))
	for _, e := range raw {
		s := settingsOf(e)
		vmid, _ := strconv.ParseInt(s["vmid"], 10, 64)
		rows = append(rows, sdnIPRow{Vnet: s["vnet"], Zone: s["zone"], Subnet: s["subnet"], IP: s["ip"], MAC: strings.ToUpper(s["mac"]), VMID: vmid, Hostname: s["hostname"], Gateway: s["gateway"] == "1"})
	}
	slices.SortFunc(rows, func(a, b sdnIPRow) int {
		return cmp.Or(cmp.Compare(a.Vnet, b.Vnet), addressOrder(a.IP, b.IP))
	})

	return rows, nil
}

// addressOrder orders two addresses as numbers, one PVE wrote otherwise as text.
func addressOrder(a, b string) int {
	x, errA := netip.ParseAddr(a)
	y, errB := netip.ParseAddr(b)
	if errA != nil || errB != nil {
		return cmp.Compare(a, b)
	}

	return x.Compare(y)
}

// dhcpZone is the zone a vnet is in, and an error unless it hands out addresses by DHCP from PVE's own IPAM, the only place a fixed address is used.
func dhcpZone(ctx context.Context, r *registry, vnet string) (string, error) {
	zone, err := zoneOf(ctx, r, vnet)
	if err != nil {
		return "", err
	}
	settings, err := sdnConfig(ctx, r, "/cluster/sdn/zones/"+url.PathEscape(zone))
	switch {
	case err != nil:
		return "", err
	case settings["dhcp"] == "" || settings["ipam"] != "pve":
		return "", fmt.Errorf("the zone %s of %s hands out no addresses by DHCP from PVE's IPAM, so a fixed address there is never used: sdn_zone_update sets dhcp to dnsmasq and ipam to pve", zone, vnet)
	}

	return zone, nil
}

// appliedSubnet is an error when no subnet of the vnet that is on the nodes holds the address, since PVE holds one only in an applied subnet.
func appliedSubnet(ctx context.Context, r *registry, vnet string, ip netip.Addr) error {
	refused := fmt.Errorf("no subnet of %s on the nodes holds %s: give an address in one, or sdn_apply a new subnet first", vnet, ip)
	type applied struct {
		Vnet string `json:"vnet"`
	}
	var vnets []applied
	if err := readCall(ctx, r.pve, "/cluster/sdn/vnets?running=1", &vnets); err != nil {
		return fmt.Errorf("reading the vnets on the nodes: %w", err)
	}
	// PVE refuses to list the subnets of a vnet that waits to be applied
	if !slices.ContainsFunc(vnets, func(v applied) bool { return v.Vnet == vnet }) {
		return refused
	}

	var subnets []struct {
		CIDR string `json:"cidr"`
	}
	if err := readCall(ctx, r.pve, "/cluster/sdn/vnets/"+url.PathEscape(vnet)+"/subnets?running=1", &subnets); err != nil {
		return fmt.Errorf("reading the subnets of %s on the nodes: %w", vnet, err)
	}
	for _, s := range subnets {
		if p, err := netip.ParsePrefix(s.CIDR); err == nil && p.Contains(ip) {
			return nil
		}
	}

	return refused
}

// macAddress is a card's MAC address as PVE writes it, or an error when it is not one.
func macAddress(mac string) (string, error) {
	parts := strings.Split(mac, ":")
	if len(parts) != 6 || slices.ContainsFunc(parts, func(p string) bool { _, err := strconv.ParseUint(p, 16, 8); return len(p) != 2 || err != nil }) {
		return "", fmt.Errorf("%q is not a MAC address: six pairs of hex digits between colons, as BC:24:11:00:00:01", mac)
	}

	return strings.ToUpper(mac), nil
}

func registerSDNAddresses(r *registry) {
	type ipListIn struct {
		Vnet string `json:"vnet,omitempty" jsonschema:"only this vnet's addresses"`
		mcpregistry.PageIn
	}
	type ipListOut struct {
		Addresses []sdnIPRow `json:"addresses"      jsonschema:"by vnet, then address"`
		Note      string     `json:"note,omitempty"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "sdn_ip_list",
		Description: "List the addresses PVE's own IPAM holds in the software-defined network: those handed to guests' cards, those held for a card by its MAC address, and each subnet's gateway. PVE lists only zones that hand addresses out by DHCP.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ipListIn) (*mcp.CallToolResult, ipListOut, error) {
		out := ipListOut{}
		rows, err := sdnIPs(ctx, r)
		if err != nil {
			return nil, out, err
		}
		rows = slices.DeleteFunc(rows, func(a sdnIPRow) bool { return in.Vnet != "" && a.Vnet != in.Vnet })
		out.Addresses, out.PageOut = mcpregistry.Page(rows, in.PageIn)
		if len(rows) == 0 {
			out.Note = "PVE lists the addresses of a zone only when it hands them out by DHCP (dhcp: dnsmasq) from PVE's IPAM"
		}

		return nil, out, nil
	})

	type ipSetIn struct {
		Vnet   string `json:"vnet"              jsonschema:"the vnet, by name, as sdn_list gives it"`
		IP     string `json:"ip"                jsonschema:"the address, inside one of the vnet's subnets: 10.0.0.50"`
		MAC    string `json:"mac"               jsonschema:"the MAC address of the card it is held for: BC:24:11:00:00:01"`
		DryRun bool   `json:"dry_run,omitempty" jsonschema:"say what would change and change nothing"`
	}
	type ipOut struct {
		changed
		Addresses []sdnIPRow `json:"addresses,omitempty" jsonschema:"the vnet's addresses once changed; none on a dry run"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "sdn_ip_set",
		Description: "Hold an address of a vnet for a card, by its MAC address, so DHCP always hands it that one. One held for another card is moved to this one; one handed to a guest, or a gateway, is refused. It is used at once, with no sdn_apply.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ipSetIn) (*mcp.CallToolResult, ipOut, error) {
		out := ipOut{Changes: []string{}, DryRun: in.DryRun}
		mac, err := macAddress(in.MAC)
		if err != nil {
			return nil, out, err
		}
		ip, err := netip.ParseAddr(in.IP)
		if err != nil {
			return nil, out, fmt.Errorf("%q is not an address", in.IP)
		}
		if _, err := dhcpZone(ctx, r, in.Vnet); err != nil {
			return nil, out, err
		}
		if err := appliedSubnet(ctx, r, in.Vnet, ip); err != nil {
			return nil, out, err
		}
		rows, err := sdnIPs(ctx, r)
		if err != nil {
			return nil, out, err
		}

		path := "/cluster/sdn/vnets/" + url.PathEscape(in.Vnet) + "/ips"
		if i := slices.IndexFunc(rows, func(a sdnIPRow) bool { return a.Vnet == in.Vnet && a.IP == in.IP }); i >= 0 {
			have := rows[i]
			switch {
			case have.MAC == mac:
				out.noted("nothing needed doing: %s on %s is already held for %s", in.IP, in.Vnet, mac)
				out.Addresses = slices.DeleteFunc(rows, func(a sdnIPRow) bool { return a.Vnet != in.Vnet })

				return nil, out, nil
			case have.Gateway:
				return nil, out, fmt.Errorf("%s is the gateway of %s, and is held for no card", in.IP, have.Subnet)
			case have.VMID != 0:
				return nil, out, fmt.Errorf("%s on %s was handed to guest %d: sdn_ip_delete frees it first", in.IP, in.Vnet, have.VMID)
			}
			out.did("would move %s on %s from %s to %s", "moved %s on %s from %s to %s", in.IP, in.Vnet, have.MAC, mac)
			if in.DryRun {
				return nil, out, nil
			}
			// PVE's own change of an address loses the address on the way, so the old one is taken away and the new one made
			if err := deleteCall(ctx, r.pve, path, url.Values{"ip": {in.IP}, "mac": {have.MAC}}); err != nil {
				return nil, out, fmt.Errorf("freeing %s on %s: %w", in.IP, in.Vnet, err)
			}
		} else {
			out.did("would hold %s on %s for %s", "held %s on %s for %s", in.IP, in.Vnet, mac)
			if in.DryRun {
				return nil, out, nil
			}
		}

		if err := settingsCall(ctx, r.pve, http.MethodPost, path, map[string]string{"ip": in.IP, "mac": mac}, nil); err != nil {
			return nil, out, fmt.Errorf("holding %s on %s for %s: %w", in.IP, in.Vnet, mac, err)
		}
		rows, err = sdnIPs(ctx, r)
		out.Addresses = slices.DeleteFunc(rows, func(a sdnIPRow) bool { return a.Vnet != in.Vnet })

		return nil, out, err
	})

	type ipDeleteIn struct {
		Vnet    string `json:"vnet"              jsonschema:"the vnet, by name, as sdn_list gives it"`
		IP      string `json:"ip"                jsonschema:"the address, as sdn_ip_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"free it: without this the answer says what would go and removes nothing"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "sdn_ip_delete",
		Description: "Free an address PVE's IPAM holds on a vnet, whether held for a card or handed to a guest; a gateway is refused. DHCP may then hand it to another card. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ipDeleteIn) (*mcp.CallToolResult, sdnDeleteOut, error) {
		out := sdnDeleteOut{Name: in.IP}
		rows, err := sdnIPs(ctx, r)
		if err != nil {
			return nil, out, err
		}
		i := slices.IndexFunc(rows, func(a sdnIPRow) bool { return a.Vnet == in.Vnet && a.IP == in.IP })
		switch {
		case i < 0:
			return nil, out, fmt.Errorf("PVE's IPAM holds no address %s on %s: sdn_ip_list lists them", in.IP, in.Vnet)
		case rows[i].Gateway:
			return nil, out, fmt.Errorf("%s is the gateway of %s, which goes only with the subnet: sdn_subnet_update changes it", in.IP, rows[i].Subnet)
		}

		have := rows[i]
		holder := "the card " + have.MAC
		if have.VMID != 0 {
			holder = fmt.Sprintf("guest %d's card %s", have.VMID, have.MAC)
		}
		out.goes("%s on %s, held for %s", in.IP, in.Vnet, holder)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm frees it"

			return nil, out, nil
		}
		query := url.Values{"ip": {in.IP}}
		if have.MAC != "" {
			query.Set("mac", have.MAC)
		}
		if err := deleteCall(ctx, r.pve, "/cluster/sdn/vnets/"+url.PathEscape(in.Vnet)+"/ips", query); err != nil {
			return nil, out, fmt.Errorf("freeing %s on %s: %w", in.IP, in.Vnet, err)
		}
		out.done()

		return nil, out, nil
	})
}

func registerSDNUndo(r *registry) {
	type rollbackIn struct {
		Confirm bool `json:"confirm,omitempty" jsonschema:"throw them away: without this the answer says what would go and throws nothing away"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "sdn_rollback",
		Description: "Throw away every change to the software-defined network that waits for sdn_apply, so its settings are again as on the nodes. An IPAM, a DNS server or a fixed address is changed at once, and stays. Without confirm the answer says what would go.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in rollbackIn) (*mcp.CallToolResult, sdnDeleteOut, error) {
		out := sdnDeleteOut{Name: "every change waiting"}
		todo, err := everyWaiting(ctx, r)
		if err != nil {
			return nil, out, err
		}
		if len(todo) == 0 {
			out.Note = "nothing needed doing: no change to the network waits"

			return nil, out, nil
		}

		for _, change := range todo {
			out.goes("the change to %s", change)
		}
		if !in.Confirm {
			out.Note = "nothing was thrown away: confirm throws them away"

			return nil, out, nil
		}
		if _, err := r.pve.PostClusterSdnRollback(ctx, pve.PostClusterSdnRollbackRequest{}); err != nil {
			return nil, out, fmt.Errorf("throwing away the network's changes: %w", err)
		}
		out.done()

		return nil, out, nil
	})

	type unlockIn struct {
		DryRun bool `json:"dry_run,omitempty" jsonschema:"say what would be done and free nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "sdn_unlock",
		Description: "Free the software-defined network's settings when a program locked them and did not let go, which stops every change with \"invalid lock token\". PVE does not say whether they were locked, so this frees them either way.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in unlockIn) (*mcp.CallToolResult, changed, error) {
		out := changed{Changes: []string{}, DryRun: in.DryRun}
		// PVE has no call that says whether the settings are locked, and asking for the lock while another holds it waits, so they are freed either way
		out.did("would free the network's settings of any lock a program left", "freed the network's settings of any lock a program left")
		if in.DryRun {
			return nil, out, nil
		}
		if _, err := r.pve.DeleteClusterSdnLock(ctx, pve.DeleteClusterSdnLockOptions{Force: new(true)}); err != nil {
			return nil, out, fmt.Errorf("freeing the network's settings: %w", err)
		}

		return nil, out, nil
	})
}

func registerSDNStatus(r *registry) {
	type sdnStatusIn struct {
		Node   string `json:"node,omitempty"   jsonschema:"the node; the only one, or the one the tools were given, unless given"`
		Zone   string `json:"zone,omitempty"   jsonschema:"also show this zone's vnets and bridges there, and for an EVPN zone its routes"`
		Vnet   string `json:"vnet,omitempty"   jsonschema:"also show the MAC addresses an EVPN vnet has learned there"`
		Fabric string `json:"fabric,omitempty" jsonschema:"also show this fabric's cards, neighbours and routes there"`
	}
	type sdnStatusOut struct {
		Node       string           `json:"node"`
		Zones      []map[string]any `json:"zones"                 jsonschema:"each zone on the node, with how it is there"`
		Vnets      []map[string]any `json:"vnets,omitempty"       jsonschema:"the zone's vnets on the node, with how each is there"`
		Bridges    []map[string]any `json:"bridges,omitempty"     jsonschema:"the zone's bridges on the node, with the cards on each"`
		ZoneRoutes []map[string]any `json:"zone_routes,omitempty" jsonschema:"for an EVPN zone, the routes it has learned there"`
		MACs       []map[string]any `json:"macs,omitempty"        jsonschema:"for an EVPN vnet, the MAC addresses it has learned there"`
		Interfaces []map[string]any `json:"interfaces,omitempty"  jsonschema:"the fabric's cards on the node, with how each is"`
		Neighbors  []map[string]any `json:"neighbors,omitempty"   jsonschema:"the other nodes the fabric reaches from here"`
		Routes     []map[string]any `json:"routes,omitempty"      jsonschema:"the routes the fabric gives the node"`
		Note       string           `json:"note,omitempty"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "sdn_status",
		Description: "Show how the software-defined network is on a node: each zone there, and on asking a zone's vnets and bridges, what an EVPN zone or vnet has learned, or a fabric's cards, neighbours and routes. It reads what runs, not the settings.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnStatusIn) (*mcp.CallToolResult, sdnStatusOut, error) {
		out := sdnStatusOut{}
		node := cmp.Or(in.Node, askedNode(ctx, r))
		node, err := nodeFor(ctx, r, node)
		if err != nil {
			return nil, out, err
		}
		out.Node = node
		at := "/nodes/" + url.PathEscape(node) + "/sdn"

		read := func(path, what string, into *[]map[string]any) error {
			if err := readCall(ctx, r.pve, at+path, into); err != nil {
				return fmt.Errorf("reading %s on %s: %w", what, node, err)
			}
			if *into == nil {
				*into = []map[string]any{}
			}

			return nil
		}
		if err := read("/zones", "the zones", &out.Zones); err != nil {
			return nil, out, err
		}

		if in.Zone != "" {
			z := "/zones/" + url.PathEscape(in.Zone)
			if err := read(z+"/content", "the vnets of "+in.Zone, &out.Vnets); err != nil {
				return nil, out, err
			}
			if err := read(z+"/bridges", "the bridges of "+in.Zone, &out.Bridges); err != nil {
				return nil, out, err
			}
			// only an EVPN zone learns routes, and PVE refuses to show those of any other
			if err := read(z+"/ip-vrf", "the routes of "+in.Zone, &out.ZoneRoutes); err != nil {
				out.ZoneRoutes = nil
				if !strings.Contains(err.Error(), "EVPN") {
					return nil, out, err
				}
			}
		}
		if in.Vnet != "" {
			if err := read("/vnets/"+url.PathEscape(in.Vnet)+"/mac-vrf", "the MAC addresses of "+in.Vnet, &out.MACs); err != nil {
				if !strings.Contains(err.Error(), "EVPN") {
					return nil, out, err
				}
				out.MACs = nil
				out.Note = sentences(out.Note, fmt.Sprintf("the vnet %s is not in an EVPN zone, which alone learns MAC addresses", in.Vnet))
			}
		}
		if in.Fabric != "" {
			f := "/fabrics/" + url.PathEscape(in.Fabric)
			for _, part := range []struct {
				path, what string
				into       *[]map[string]any
			}{{"/interfaces", "cards", &out.Interfaces}, {"/neighbors", "neighbours", &out.Neighbors}, {"/routes", "routes", &out.Routes}} {
				if err := read(f+part.path, "the "+part.what+" of the fabric "+in.Fabric, part.into); err != nil {
					return nil, out, err
				}
			}
		}

		return nil, out, nil
	})
}

// pveSaid is what PVE said went wrong, in its words, or the error as it is when PVE said nothing.
func pveSaid(err error) string {
	if said := client.Messages(err); len(said) > 0 {
		return strings.TrimSpace(strings.Join(said, "; "))
	}

	return err.Error()
}

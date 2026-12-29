package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A node's own setup: its network cards and bridges, how it looks names up, its clock and hosts file, the services it runs, and switching it off,
// waking it, or putting it into maintenance.

// nodeAt is the path a node's calls start with.
func nodeAt(node string) string { return "/nodes/" + url.PathEscape(node) }

// answerWith reads an answer's data into the value given and gives back what PVE sent beside it, such as the changes a node's network has waiting.
func answerWith(ctx context.Context, c *pve.Client, path string, into any) (map[string]json.RawMessage, error) {
	req, err := c.Client.NewRequest(ctx, client.RequestOptions{ExpectedStatusCodes: []int{http.StatusOK}, HTTPMethod: http.MethodGet, Path: "/api2/json" + path})
	if err != nil {
		return nil, err
	}
	resp, err := req.Execute(ctx)
	if err != nil {
		return nil, err
	}
	var body string
	if err := resp.Text(&body); err != nil {
		return nil, err
	}

	var whole map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &whole); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	data := whole["data"]
	if len(data) == 0 {
		data = json.RawMessage("null")
	}
	if err := json.Unmarshal(data, into); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	delete(whole, "data")

	return whole, nil
}

// netRow is one of a node's network cards, bridges, bonds or VLANs, as it is set once the changes waiting are applied.
type netRow struct {
	Iface     string            `json:"iface"`
	Type      string            `json:"type"               jsonschema:"eth for a card, bridge, bond, vlan, or an Open vSwitch one"`
	Active    bool              `json:"active"             jsonschema:"whether it is up now"`
	Autostart bool              `json:"autostart"          jsonschema:"whether it comes up with the node"`
	CIDR      string            `json:"cidr,omitempty"     jsonschema:"its address and network, 192.0.2.11/24"`
	Gateway   string            `json:"gateway,omitempty"`
	CIDR6     string            `json:"cidr6,omitempty"`
	Gateway6  string            `json:"gateway6,omitempty"`
	Ports     []string          `json:"ports,omitempty"    jsonschema:"the cards a bridge or bond joins"`
	Comment   string            `json:"comment,omitempty"`
	Settings  map[string]string `json:"settings,omitempty" jsonschema:"its other settings by PVE's names, as node_network_set takes them"`
}

// netShown are the settings a row shows by its own name, or that PVE works out itself, left out of its other settings.
var netShown = []string{"iface", "type", "active", "autostart", "cidr", "gateway", "cidr6", "gateway6", "bridge_ports", "slaves", "comments", "address", "netmask", "address6", "netmask6", "families", "method", "method6", "priority", "exists"}

func netRowOf(s map[string]string) netRow {
	row := netRow{Iface: s["iface"], Type: s["type"], Active: s["active"] == "1", Autostart: s["autostart"] == "1", CIDR: s["cidr"], Gateway: s["gateway"], CIDR6: s["cidr6"], Gateway6: s["gateway6"], Ports: strings.Fields(cmp.Or(s["bridge_ports"], s["slaves"])), Comment: strings.TrimSpace(s["comments"]), Settings: map[string]string{}}
	for k, v := range s {
		if v != "" && !slices.Contains(netShown, k) {
			row.Settings[k] = v
		}
	}

	return row
}

// nodeNetwork is a node's network by name, as set once the changes waiting are applied, and those changes as a diff of its network file.
func nodeNetwork(ctx context.Context, r *registry, node, kind string) (ifaces map[string]map[string]string, diff string, err error) {
	path := nodeAt(node) + "/network"
	if kind != "" {
		path += "?type=" + url.QueryEscape(kind)
	}
	var raw []map[string]json.RawMessage
	extra, err := answerWith(ctx, r.pve, path, &raw)
	if err != nil {
		return nil, "", fmt.Errorf("listing %s's network: %w", node, err)
	}

	var pending string
	if c, ok := extra["changes"]; ok {
		_ = json.Unmarshal(c, &pending)
	}

	return byName(raw, "iface"), pending, nil
}

// hostLine is one line of a node's hosts file: an address and the names it goes by.
type hostLine struct {
	Address string   `json:"address"`
	Names   []string `json:"names"`
}

// hostFields is a hosts file's line without its comment, as fields: the address, then its names.
func hostFields(line string) []string {
	before, _, _ := strings.Cut(line, "#")

	return strings.Fields(before)
}

func hostLines(data string) []hostLine {
	out := []hostLine{}
	for l := range strings.Lines(data) {
		if f := hostFields(l); len(f) > 1 {
			out = append(out, hostLine{Address: f[0], Names: f[1:]})
		}
	}

	return out
}

// hostsChanged is a hosts file with the lines for the addresses given set to the names given, and the lines for the addresses or names to remove
// taken out, each change said.
func (c *changed) hostsChanged(data string, set map[string]string, remove []string) string {
	lines := strings.Split(strings.TrimRight(data, "\n"), "\n")
	for _, addr := range slices.Sorted(maps.Keys(set)) {
		want := strings.Join(append([]string{addr}, strings.Fields(set[addr])...), " ")
		at := slices.IndexFunc(lines, func(l string) bool { f := hostFields(l); return len(f) > 0 && f[0] == addr })
		switch {
		case at < 0:
			lines = append(lines, want)
			c.did("would add %q to the hosts file", "added %q to the hosts file", want)
		case strings.Join(hostFields(lines[at]), " ") != want:
			c.did("would change %q in the hosts file to %q", "changed %q in the hosts file to %q", strings.TrimSpace(lines[at]), want)
			lines[at] = want
		}
	}
	for _, gone := range remove {
		lines = slices.DeleteFunc(lines, func(l string) bool {
			f := hostFields(l)
			if len(f) == 0 || (f[0] != gone && !slices.Contains(f[1:], gone)) {
				return false
			}
			c.did("would take %q out of the hosts file", "took %q out of the hosts file", strings.TrimSpace(l))

			return true
		})
	}

	return strings.Join(lines, "\n") + "\n"
}

// nodeSettings is what node_settings_get answers.
type nodeSettings struct {
	Node     string            `json:"node"`
	Search   string            `json:"dns_search,omitempty" jsonschema:"the domain a short name is looked up in"`
	DNS      []string          `json:"dns_servers"          jsonschema:"the servers it looks names up with, in the order it asks them"`
	Timezone string            `json:"timezone"`
	Time     string            `json:"time"                 jsonschema:"its clock now"`
	Hosts    []hostLine        `json:"hosts"                jsonschema:"its hosts file's lines, without comments"`
	Settings map[string]string `json:"settings"             jsonschema:"its own settings by PVE's names, as node_settings_set takes them: description, wakeonlan (the MAC address node_power wakes it by), startall-onboot-delay (seconds before its guests start) and the rest"`
}

// nodeSettingsOf reads a node's settings, with the hosts file and its own settings as read, which a change sends back with their digests.
func nodeSettingsOf(ctx context.Context, r *registry, node string) (out nodeSettings, hosts, config map[string]string, err error) {
	out = nodeSettings{Node: node, DNS: []string{}}
	dns, err := entryAt(ctx, r, nodeAt(node)+"/dns")
	if err != nil {
		return out, nil, nil, fmt.Errorf("reading %s's name servers: %w", node, err)
	}
	clock, err := entryAt(ctx, r, nodeAt(node)+"/time")
	if err != nil {
		return out, nil, nil, fmt.Errorf("reading %s's clock: %w", node, err)
	}
	if hosts, err = entryAt(ctx, r, nodeAt(node)+"/hosts"); err != nil {
		return out, nil, nil, fmt.Errorf("reading %s's hosts file: %w", node, err)
	}
	if config, err = entryAt(ctx, r, nodeAt(node)+"/config"); err != nil {
		return out, nil, nil, fmt.Errorf("reading %s's settings: %w", node, err)
	}

	out.Search, out.Timezone, out.Hosts, out.Settings = dns["search"], clock["timezone"], hostLines(hosts["data"]), maps.Clone(config)
	for _, k := range []string{"dns1", "dns2", "dns3"} {
		if dns[k] != "" {
			out.DNS = append(out.DNS, dns[k])
		}
	}
	if seconds, err := strconv.ParseInt(clock["time"], 10, 64); err == nil {
		out.Time = when(seconds)
	}
	delete(out.Settings, "digest")

	return out, hosts, config, nil
}

// serviceRow is one of the services a node runs.
type serviceRow struct {
	Service     string `json:"service"`
	Description string `json:"description,omitempty"`
	Running     bool   `json:"running"`
	State       string `json:"state"                 jsonschema:"as systemd says: running, dead, exited"`
	UnitState   string `json:"unit_state,omitempty"  jsonschema:"whether it starts with the node: enabled, disabled, static, masked"`
}

func services(ctx context.Context, r *registry, node string) ([]serviceRow, error) {
	all, err := entries(ctx, r, nodeAt(node)+"/services", "service")
	if err != nil {
		return nil, fmt.Errorf("listing %s's services: %w", node, err)
	}
	rows := make([]serviceRow, 0, len(all))
	for _, name := range slices.Sorted(maps.Keys(all)) {
		s := all[name]
		rows = append(rows, serviceRow{Service: name, Description: s["desc"], Running: s["active-state"] == "active", State: s["state"], UnitState: s["unit-state"]})
	}

	return rows, nil
}

// apiServices are the services PVE's API on a node runs on: stopping one cuts this server off from the node.
var apiServices = []string{"pveproxy", "pvedaemon", "pve-cluster"}

// nodeStatus is whether the cluster has a node of that name, and whether it is up.
func nodeStatus(ctx context.Context, r *registry, node string) (online bool, err error) {
	res, err := r.pve.GetNodes(ctx)
	if err != nil {
		return false, fmt.Errorf("listing the nodes: %w", err)
	}
	i := slices.IndexFunc(res.Answer, func(n pve.GetNodesAnswer) bool { return n.Node == node })
	if i < 0 {
		return false, fmt.Errorf("there is no node %q in the cluster: node_list lists them", node)
	}

	return res.Answer[i].Status == "online", nil
}

// runningOn are the guests running on a node, as sentences name them.
func runningOn(ctx context.Context, r *registry, node string) ([]string, error) {
	res, err := r.pve.GetClusterResources(ctx, pve.GetClusterResourcesOptions{Type: "vm"})
	if err != nil {
		return nil, fmt.Errorf("listing the guests: %w", err)
	}
	out := []string{}
	for _, g := range res.Answer {
		if g.Node == node && g.Status == "running" {
			out = append(out, guestRef{VMID: g.Vmid, Name: g.Name}.named())
		}
	}
	slices.Sort(out)

	return out, nil
}

// askedNode is the node this server asks, which answers for the rest; none when the cluster cannot say.
func askedNode(ctx context.Context, r *registry) string {
	res, err := r.pve.GetClusterStatus(ctx)
	if err != nil {
		return ""
	}
	for _, n := range res.Answer {
		if n.Type == "node" && bool(n.Local) {
			return n.Name
		}
	}

	return ""
}

// diffLines are the changes waiting on a node's network as the lines of a diff of its network file, as a diff is read a line at a time.
func diffLines(diff string) []string {
	return strings.Split(strings.TrimRight(diff, "\n"), "\n")
}

// inMaintenance is whether high availability holds a node in maintenance, as its manager says; false when it says nothing of the node.
func inMaintenance(ctx context.Context, r *registry, node string) (bool, error) {
	var status struct {
		Manager struct {
			Nodes map[string]string `json:"node_status"`
		} `json:"manager_status"`
	}
	if err := readCall(ctx, r.pve, "/cluster/ha/status/manager_status", &status); err != nil {
		return false, fmt.Errorf("reading which nodes are in maintenance: %w", err)
	}

	return status.Manager.Nodes[node] == "maintenance", nil
}

func registerNodeAdminTools(r *registry) {
	registerNodeNetworkTools(r)
	registerNodeSettingsTools(r)
	registerNodeServiceTools(r)
	registerNodePowerTools(r)
}

func registerNodeNetworkTools(r *registry) {
	type nodeNetworkListIn struct {
		Node string `json:"node"           jsonschema:"the node, as node_list names it"`
		Type string `json:"type,omitempty" jsonschema:"only this kind: bridge, bond, eth, vlan, any_bridge for every kind of bridge"`
		mcpregistry.PageIn
	}
	type nodeNetworkListOut struct {
		Node       string   `json:"node"`
		Interfaces []netRow `json:"interfaces"        jsonschema:"by name, as set once the changes waiting are applied"`
		Pending    []string `json:"pending,omitempty" jsonschema:"changes made and not yet applied, as the lines of a diff of the node's network file; node_network_apply applies them or takes them back"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_network_list",
		Description: "List a node's network cards, bridges, bonds and VLANs: each one's address, gateway, the cards a bridge joins, and whether it is up now, with any changes made and not yet applied.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeNetworkListIn) (*mcp.CallToolResult, nodeNetworkListOut, error) {
		out := nodeNetworkListOut{Node: in.Node}
		all, pending, err := nodeNetwork(ctx, r, in.Node, in.Type)
		if err != nil {
			return nil, out, err
		}
		rows := make([]netRow, 0, len(all))
		for _, name := range slices.Sorted(maps.Keys(all)) {
			rows = append(rows, netRowOf(all[name]))
		}
		out.Interfaces, out.PageOut = mcpregistry.Page(rows, in.PageIn)
		if pending != "" {
			out.Pending = diffLines(pending)
		}

		return nil, out, nil
	})

	type nodeNetworkOut struct {
		changed
		Interface *netRow  `json:"interface,omitempty" jsonschema:"as it is set once changed; none on a dry run"`
		Pending   []string `json:"pending,omitempty"   jsonschema:"the node's changes waiting to be applied, this one among them, as the lines of a diff"`
	}
	type nodeNetworkSetIn struct {
		Node     string            `json:"node"               jsonschema:"the node, as node_list names it"`
		Iface    string            `json:"iface"              jsonschema:"its name: vmbr1 for a bridge, bond0, a card's name, or vmbr0.20 for a VLAN"`
		Type     string            `json:"type,omitempty"     jsonschema:"for a new one, what kind: bridge, bond, vlan, eth, OVSBridge, OVSBond, OVSPort or OVSIntPort"`
		Settings map[string]string `json:"settings,omitempty" jsonschema:"its settings by PVE's names: {\"cidr\": \"10.98.0.1/24\", \"bridge_ports\": \"eno2\", \"autostart\": \"1\", \"comments\": \"lab\"}"`
		Remove   []string          `json:"remove,omitempty"   jsonschema:"settings to take away, as gateway"`
		DryRun   bool              `json:"dry_run,omitempty"  jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "node_network_set",
		Description: "Make a bridge, bond or VLAN on a node, or change a network card's or bridge's settings by PVE's names. The change waits, with the node's others, until node_network_apply puts them in place. Each change is said with what it was; what is already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeNetworkSetIn) (*mcp.CallToolResult, nodeNetworkOut, error) {
		out := nodeNetworkOut{Changes: []string{}, DryRun: in.DryRun}
		given, err := merged(in.Settings, nil)
		if err != nil {
			return nil, out, err
		}
		all, _, err := nodeNetwork(ctx, r, in.Node, "")
		if err != nil {
			return nil, out, err
		}

		path := nodeAt(in.Node) + "/network"
		have := all[in.Iface]
		switch {
		case have == nil && in.Type == "":
			return nil, out, fmt.Errorf("%s has no %s: give type to make one", in.Node, in.Iface)
		case have == nil && len(in.Remove) > 0:
			return nil, out, fmt.Errorf("%s has no %s to take settings away from", in.Node, in.Iface)
		case have == nil:
			send := maps.Clone(given)
			send["iface"], send["type"] = in.Iface, in.Type
			out.did("would make the %s %s on %s", "made the %s %s on %s", in.Type, in.Iface, in.Node)
			for _, k := range slices.Sorted(maps.Keys(given)) {
				out.did("would set its %s to %s", "set its %s to %s", k, given[k])
			}
			if in.DryRun {
				return nil, out, nil
			}
			if err := settingsCall(ctx, r.pve, http.MethodPost, path, send, nil); err != nil {
				return nil, out, fmt.Errorf("making %s on %s: %w", in.Iface, in.Node, err)
			}
		case in.Type != "" && in.Type != have["type"]:
			return nil, out, fmt.Errorf("%s on %s is a %s, and its kind is not changed: remove it and make it again", in.Iface, in.Node, have["type"])
		case len(given)+len(in.Remove) == 0:
			return nil, out, errors.New("give settings to set or remove to take away")
		default:
			send, cerr := out.changesTo(have, given, in.Remove)
			switch {
			case cerr != nil:
				return nil, out, cerr
			case len(send) == 0:
				out.noted("nothing needed doing: %s on %s is already as asked", in.Iface, in.Node)
			case in.DryRun:
				return nil, out, nil
			default:
				send["type"] = have["type"]
				if err := settingsCall(ctx, r.pve, http.MethodPut, path+"/"+url.PathEscape(in.Iface), send, nil); err != nil {
					return nil, out, fmt.Errorf("changing %s on %s: %w", in.Iface, in.Node, err)
				}
			}
		}

		all, pending, err := nodeNetwork(ctx, r, in.Node, "")
		if err != nil {
			return nil, out, err
		}
		if s := all[in.Iface]; s != nil {
			row := netRowOf(s)
			out.Interface = &row
		}
		if pending != "" {
			out.Pending = diffLines(pending)
			out.noted("node_network_apply puts the changes waiting on %s in place", in.Node)
		}

		return nil, out, nil
	})

	type nodeNetworkDeleteIn struct {
		Node    string `json:"node"              jsonschema:"the node, as node_list names it"`
		Iface   string `json:"iface"             jsonschema:"the bridge, bond or VLAN, as node_network_list names it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type nodeNetworkDeleteOut struct {
		removal
		Node  string `json:"node"`
		Iface string `json:"iface"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "node_network_delete",
		Description: "Remove a bridge, bond or VLAN from a node; it goes when node_network_apply puts the node's changes in place. One carrying the node's gateway is refused, as it would cut the node off. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeNetworkDeleteIn) (*mcp.CallToolResult, nodeNetworkDeleteOut, error) {
		out := nodeNetworkDeleteOut{Node: in.Node, Iface: in.Iface}
		all, _, err := nodeNetwork(ctx, r, in.Node, "")
		if err != nil {
			return nil, out, err
		}
		have := all[in.Iface]
		switch {
		case have == nil:
			return nil, out, fmt.Errorf("%s has no %s: node_network_list lists what it has", in.Node, in.Iface)
		case have["gateway"] != "" || have["gateway6"] != "":
			return nil, out, fmt.Errorf("%s carries %s's way out, its gateway: removing it would cut the node off", in.Iface, in.Node)
		}

		what := have["type"] + " " + in.Iface + " on " + in.Node
		if have["cidr"] != "" {
			what += " (" + have["cidr"] + ")"
		}
		out.goes("the %s, once node_network_apply applies it", what)
		for _, name := range slices.Sorted(maps.Keys(all)) {
			if slices.Contains(strings.Fields(all[name]["bridge_ports"]+" "+all[name]["slaves"]), in.Iface) || all[name]["vlan-raw-device"] == in.Iface {
				out.goes("its place in %s", name)
			}
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}

		if err := deleteCall(ctx, r.pve, nodeAt(in.Node)+"/network/"+url.PathEscape(in.Iface), nil); err != nil {
			return nil, out, fmt.Errorf("removing %s from %s: %w", in.Iface, in.Node, err)
		}
		out.done()
		out.Note = "it goes when node_network_apply puts the changes waiting on " + in.Node + " in place"

		return nil, out, nil
	})

	type nodeNetworkApplyIn struct {
		Node   string `json:"node"              jsonschema:"the node, as node_list names it"`
		Revert bool   `json:"revert,omitempty"  jsonschema:"take the changes waiting back instead, leaving the network as it runs now"`
		Wait   int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to finish, at most 600; 120 unless given, and 0 is the 120"`
		DryRun bool   `json:"dry_run,omitempty" jsonschema:"say what would be applied and apply nothing"`
	}
	type nodeNetworkApplyOut struct {
		changed
		Pending []string `json:"pending,omitempty" jsonschema:"the changes applied or taken back, or that would be, as the lines of a diff of the node's network file"`
		Task    *taskRow `json:"task,omitempty"    jsonschema:"the task that applied them"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "node_network_apply",
		Description: "Put a node's network changes in place, as node_network_set and node_network_delete leave them waiting, without restarting it; or, with revert, take them back. The answer shows the changes as a diff of the node's network file.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeNetworkApplyIn) (*mcp.CallToolResult, nodeNetworkApplyOut, error) {
		out := nodeNetworkApplyOut{Changes: []string{}, DryRun: in.DryRun}
		_, pending, err := nodeNetwork(ctx, r, in.Node, "")
		if err != nil {
			return nil, out, err
		}
		if pending == "" {
			out.noted("nothing needed doing: %s has no network changes waiting", in.Node)

			return nil, out, nil
		}
		out.Pending = diffLines(pending)

		path := nodeAt(in.Node) + "/network"
		if in.Revert {
			out.did("would take back the network changes waiting on %s", "took back the network changes waiting on %s", in.Node)
			if in.DryRun {
				return nil, out, nil
			}
			if err := deleteCall(ctx, r.pve, path, nil); err != nil {
				return nil, out, fmt.Errorf("taking back %s's network changes: %w", in.Node, err)
			}

			return nil, out, nil
		}

		out.did("would put the network changes waiting on %s in place", "put the network changes waiting on %s in place", in.Node)
		if in.DryRun {
			return nil, out, nil
		}
		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPut, path, map[string]string{}, &upid); err != nil {
			return nil, out, fmt.Errorf("applying %s's network changes: %w", in.Node, err)
		}
		out.Task, err = followTask(ctx, r, &upid, "applying "+in.Node+"'s network changes", in.Wait, 2*time.Minute)
		out.stillRunning(out.Task)

		return nil, out, err
	})
}

func registerNodeSettingsTools(r *registry) {
	type nodeSettingsIn struct {
		Node string `json:"node" jsonschema:"the node, as node_list names it"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_settings_get",
		Description: "Read a node's own settings: the servers it looks names up with and its search domain, its time zone and clock, its hosts file, its description, the MAC address it is woken by, and how long it waits before starting its guests.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeSettingsIn) (*mcp.CallToolResult, nodeSettings, error) {
		out, _, _, err := nodeSettingsOf(ctx, r, in.Node)

		return nil, out, err
	})

	type nodeSettingsSetIn struct {
		Node        string            `json:"node"                   jsonschema:"the node, as node_list names it"`
		DNSSearch   string            `json:"dns_search,omitempty"   jsonschema:"the domain a short name is looked up in"`
		DNSServers  []string          `json:"dns_servers,omitempty"  jsonschema:"the servers to look names up with, at most three, in the order to ask them; they replace those there"`
		Timezone    string            `json:"timezone,omitempty"     jsonschema:"its time zone, as Europe/Berlin or UTC"`
		Hosts       map[string]string `json:"hosts,omitempty"        jsonschema:"hosts file lines to add or change, each address to the names it goes by: {\"192.0.2.50\": \"nas.example.net nas\"}"`
		HostsRemove []string          `json:"hosts_remove,omitempty" jsonschema:"hosts file lines to take out, by address or by a name on them"`
		Settings    map[string]string `json:"settings,omitempty"     jsonschema:"its own settings to set by PVE's names: {\"description\": \"the lab's first node\", \"wakeonlan\": \"52:54:00:00:01:11\"}"`
		Remove      []string          `json:"remove,omitempty"       jsonschema:"its own settings to take away, by name"`
		DryRun      bool              `json:"dry_run,omitempty"      jsonschema:"say what would change and change nothing"`
	}
	type nodeSettingsSetOut struct {
		changed
		Settings *nodeSettings `json:"settings,omitempty" jsonschema:"the node's settings once changed; none on a dry run"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "node_settings_set",
		Description: "Change a node's own settings: the servers it looks names up with, its search domain, its time zone, lines of its hosts file, and its description, wake-on-LAN address and the rest by PVE's names. Each change is said with what it was; what is already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeSettingsSetIn) (*mcp.CallToolResult, nodeSettingsSetOut, error) {
		out := nodeSettingsSetOut{Changes: []string{}, DryRun: in.DryRun}
		given, err := merged(in.Settings, nil)
		switch {
		case err != nil:
			return nil, out, err
		case len(in.DNSServers) > 3:
			return nil, out, fmt.Errorf("dns_servers has %d servers, and a node takes three at most", len(in.DNSServers))
		case in.DNSSearch == "" && len(in.DNSServers) == 0 && in.Timezone == "" && len(in.Hosts)+len(in.HostsRemove)+len(given)+len(in.Remove) == 0:
			return nil, out, errors.New("give what to change: dns_search, dns_servers, timezone, hosts, hosts_remove, settings or remove")
		}
		now, hosts, config, err := nodeSettingsOf(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}

		var dns map[string]string
		search, servers := cmp.Or(in.DNSSearch, now.Search), now.DNS
		if len(in.DNSServers) > 0 {
			servers = in.DNSServers
		}
		if search != now.Search || !slices.Equal(servers, now.DNS) {
			dns = map[string]string{"search": search}
			for i, s := range servers {
				dns[fmt.Sprintf("dns%d", i+1)] = s
			}
			if search != now.Search {
				out.did("would set the search domain from %s to %s", "set the search domain from %s to %s", cmp.Or(now.Search, "none"), search)
			}
			if !slices.Equal(servers, now.DNS) {
				out.did("would set the name servers from %s to %s", "set the name servers from %s to %s", cmp.Or(strings.Join(now.DNS, ", "), "none"), strings.Join(servers, ", "))
			}
		}
		zone := in.Timezone != "" && in.Timezone != now.Timezone
		if zone {
			out.did("would set the time zone from %s to %s", "set the time zone from %s to %s", now.Timezone, in.Timezone)
		}
		before := len(out.Changes)
		hostsFile := out.hostsChanged(hosts["data"], in.Hosts, in.HostsRemove)
		hostsChanged := len(out.Changes) > before
		send, err := out.changesTo(config, given, in.Remove)
		if err != nil {
			return nil, out, err
		}

		switch {
		case len(out.Changes) == 0:
			out.noted("nothing needed doing: %s is already as asked", in.Node)

			return nil, out, nil
		case in.DryRun:
			return nil, out, nil
		}
		at := nodeAt(in.Node)
		if dns != nil {
			if err := settingsCall(ctx, r.pve, http.MethodPut, at+"/dns", dns, nil); err != nil {
				return nil, out, fmt.Errorf("setting %s's name servers: %w", in.Node, err)
			}
		}
		if zone {
			if err := settingsCall(ctx, r.pve, http.MethodPut, at+"/time", map[string]string{"timezone": in.Timezone}, nil); err != nil {
				return nil, out, fmt.Errorf("setting %s's time zone: %w", in.Node, err)
			}
		}
		if hostsChanged {
			if err := settingsCall(ctx, r.pve, http.MethodPost, at+"/hosts", map[string]string{"data": hostsFile, "digest": hosts["digest"]}, nil); err != nil {
				return nil, out, fmt.Errorf("writing %s's hosts file: %w", in.Node, err)
			}
		}
		if len(send) > 0 {
			withDigest(send, config)
			if err := settingsCall(ctx, r.pve, http.MethodPut, at+"/config", send, nil); err != nil {
				return nil, out, fmt.Errorf("changing %s's settings: %w", in.Node, err)
			}
		}

		after, _, _, err := nodeSettingsOf(ctx, r, in.Node)
		out.Settings = &after

		return nil, out, err
	})
}

func registerNodeServiceTools(r *registry) {
	type nodeServiceListIn struct {
		Node string `json:"node" jsonschema:"the node, as node_list names it"`
		mcpregistry.PageIn
	}
	type nodeServiceListOut struct {
		Node     string       `json:"node"`
		Services []serviceRow `json:"services" jsonschema:"by name"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_service_list",
		Description: "List the services PVE runs on a node, its API, cluster file system, high availability, firewall, scheduler, clock, mail and the rest: whether each runs, and whether it starts with the node.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeServiceListIn) (*mcp.CallToolResult, nodeServiceListOut, error) {
		rows, err := services(ctx, r, in.Node)
		out := nodeServiceListOut{Node: in.Node}
		out.Services, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, err
	})

	type nodeServiceControlIn struct {
		Node    string `json:"node"              jsonschema:"the node, as node_list names it"`
		Service string `json:"service"           jsonschema:"the service, as node_service_list names it"`
		Action  string `json:"action"            jsonschema:"start, stop, restart, or reload to read its settings again without stopping"`
		Wait    int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to finish, at most 600; 60 unless given, and 0 is the 60"`
		DryRun  bool   `json:"dry_run,omitempty" jsonschema:"say what would be done and do nothing"`
	}
	type nodeServiceControlOut struct {
		changed
		Service *serviceRow `json:"service,omitempty" jsonschema:"the service once done; none on a dry run"`
		Task    *taskRow    `json:"task,omitempty"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "node_service_control",
		Description: "Start, stop, restart or reload one of the services PVE runs on a node. Stopping its API or cluster file system is refused, as it would cut this server off from the node: restart it instead. A service already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeServiceControlIn) (*mcp.CallToolResult, nodeServiceControlOut, error) {
		out := nodeServiceControlOut{Changes: []string{}, DryRun: in.DryRun}
		if !slices.Contains([]string{"start", "stop", "restart", "reload"}, in.Action) {
			return nil, out, fmt.Errorf("action %q is not start, stop, restart or reload", in.Action)
		}
		if in.Action == "stop" && slices.Contains(apiServices, in.Service) {
			return nil, out, fmt.Errorf("stopping %s cuts the API off on %s, and this server with it: restart it instead", in.Service, in.Node)
		}
		rows, err := services(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}
		i := slices.IndexFunc(rows, func(s serviceRow) bool { return s.Service == in.Service })
		if i < 0 {
			return nil, out, fmt.Errorf("%s runs no service %q: node_service_list lists them", in.Node, in.Service)
		}
		if have := rows[i]; (in.Action == "start" && have.Running) || (in.Action == "stop" && !have.Running) {
			out.Service = &have
			out.noted("nothing needed doing: %s on %s is %s already", in.Service, in.Node, map[bool]string{true: "running", false: "stopped"}[have.Running])

			return nil, out, nil
		}

		past := map[string]string{"start": "started", "stop": "stopped", "restart": "restarted", "reload": "reloaded"}[in.Action]
		out.did("would "+in.Action+" %s on %s", past+" %s on %s", in.Service, in.Node)
		if in.DryRun {
			return nil, out, nil
		}
		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPost, nodeAt(in.Node)+"/services/"+url.PathEscape(in.Service)+"/"+in.Action, map[string]string{}, &upid); err != nil {
			return nil, out, fmt.Errorf("asking %s to %s %s: %w", in.Node, in.Action, in.Service, err)
		}
		if out.Task, err = followTask(ctx, r, &upid, in.Action+" "+in.Service, in.Wait, time.Minute); err != nil {
			return nil, out, err
		}
		out.stillRunning(out.Task)

		rows, err = services(ctx, r, in.Node)
		if i := slices.IndexFunc(rows, func(s serviceRow) bool { return s.Service == in.Service }); i >= 0 {
			out.Service = &rows[i]
		}

		return nil, out, err
	})
}

func registerNodePowerTools(r *registry) {
	type nodePowerIn struct {
		Node       string `json:"node"                  jsonschema:"the node, as node_list names it"`
		Action     string `json:"action"                jsonschema:"reboot, shutdown, or wake to send a node that is off the wake-on-LAN packet for the MAC address its settings name"`
		WithGuests bool   `json:"with_guests,omitempty" jsonschema:"go ahead though guests run on it: PVE shuts them down first, and high availability moves those it looks after"`
		DryRun     bool   `json:"dry_run,omitempty"     jsonschema:"say what would be done and do nothing"`
	}
	type nodePowerOut struct {
		changed
		Node string `json:"node"`
		MAC  string `json:"mac,omitempty" jsonschema:"the MAC address the wake-on-LAN packet was sent for"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "node_power",
		Description: "Reboot a node or shut it down, or wake one that is off with wake-on-LAN. With guests running on it, rebooting or shutting down is refused unless with_guests is given. A node already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodePowerIn) (*mcp.CallToolResult, nodePowerOut, error) {
		out := nodePowerOut{Changes: []string{}, DryRun: in.DryRun, Node: in.Node}
		if !slices.Contains([]string{"reboot", "shutdown", "wake"}, in.Action) {
			return nil, out, fmt.Errorf("action %q is not reboot, shutdown or wake", in.Action)
		}
		online, err := nodeStatus(ctx, r, in.Node)
		switch {
		case err != nil:
			return nil, out, err
		case in.Action == "wake" && online:
			out.noted("nothing needed doing: %s is up", in.Node)

			return nil, out, nil
		case in.Action == "shutdown" && !online:
			out.noted("nothing needed doing: %s is off already", in.Node)

			return nil, out, nil
		case in.Action == "reboot" && !online:
			return nil, out, fmt.Errorf("%s is off: wake starts it", in.Node)
		}

		if in.Action == "wake" {
			out.did("would send %s the wake-on-LAN packet", "sent %s the wake-on-LAN packet", in.Node)
			if in.DryRun {
				return nil, out, nil
			}
			if err := settingsCall(ctx, r.pve, http.MethodPost, nodeAt(in.Node)+"/wakeonlan", map[string]string{}, &out.MAC); err != nil {
				return nil, out, fmt.Errorf("waking %s: %w; node_settings_set sets wakeonlan to the MAC address of the card it is woken by", in.Node, err)
			}
			out.noted("node_list shows %s up once it has started", in.Node)

			return nil, out, nil
		}

		running, err := runningOn(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}
		if len(running) > 0 && !in.WithGuests {
			return nil, out, fmt.Errorf("%s runs %s: give with_guests to %s it all the same, or move them off with guest_migrate first", in.Node, strings.Join(running, ", "), in.Action)
		}
		past := map[string]string{"reboot": "rebooted", "shutdown": "shut down"}[in.Action]
		out.did("would "+map[string]string{"reboot": "reboot", "shutdown": "shut down"}[in.Action]+" %s", past+" %s", in.Node)
		if len(running) > 0 {
			out.did("would shut down %s with it", "shut down %s with it", strings.Join(running, ", "))
		}
		if in.DryRun {
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, nodeAt(in.Node)+"/status", map[string]string{"command": in.Action}, nil); err != nil {
			return nil, out, fmt.Errorf("asking %s to %s: %w", in.Node, in.Action, err)
		}
		if askedNode(ctx, r) == in.Node {
			out.noted("%s is the node this server asks: calls fail until it is back", in.Node)
		}

		return nil, out, nil
	})

	type nodeMaintenanceIn struct {
		Node        string `json:"node"              jsonschema:"the node, as node_list names it"`
		Maintenance bool   `json:"maintenance"       jsonschema:"true to put it into maintenance, false to bring it back"`
		DryRun      bool   `json:"dry_run,omitempty" jsonschema:"say what would be done and do nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "node_maintenance",
		Description: "Put a node into maintenance, so high availability moves the guests it looks after off it and puts none there, or bring it back. A node already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeMaintenanceIn) (*mcp.CallToolResult, changed, error) {
		out := changed{Changes: []string{}, DryRun: in.DryRun}
		if _, err := nodeStatus(ctx, r, in.Node); err != nil {
			return nil, out, err
		}
		now, err := inMaintenance(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}
		if now == in.Maintenance {
			out.noted("nothing needed doing: %s is %s maintenance already", in.Node, map[bool]string{true: "in", false: "out of"}[in.Maintenance])

			return nil, out, nil
		}

		mode := map[bool]string{true: "enable", false: "disable"}[in.Maintenance]
		if in.Maintenance {
			out.did("would put %s into maintenance", "put %s into maintenance", in.Node)
		} else {
			out.did("would bring %s back from maintenance", "brought %s back from maintenance", in.Node)
		}
		if in.DryRun {
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPut, nodeAt(in.Node)+"/maintenance", map[string]string{"maintenance-mode": mode}, nil); err != nil {
			return nil, out, fmt.Errorf("changing %s's maintenance: %w", in.Node, err)
		}
		out.noted("high availability takes a minute or so to act on it: ha_status shows where it is")

		return nil, out, nil
	})
}

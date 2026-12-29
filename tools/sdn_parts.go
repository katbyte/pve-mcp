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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The parts of the software-defined network beside its zones: controllers that route for EVPN zones, IPAMs that keep the addresses zones hand out,
// DNS servers guests' names are registered with, fabrics that route the nodes' own network, and the prefix lists and route maps that filter routes.

// sdnPartKind is a kind of part PVE keeps by name under one path, each with a kind of its own: a controller, an IPAM, a DNS server or a fabric.
type sdnPartKind struct {
	// tool is what its tools' names start with, and what how it is said
	tool, what string
	// path is where it is made, list where they are listed, key the setting that names one, and kind the one that says what kind it is
	path, list, key, kind string
	// applied is whether a change waits for sdn_apply: an IPAM's and a DNS server's are made at once
	applied bool
	// secret is the setting holding its secret, read from a file and never shown
	secret string
	// lists are the settings PVE takes only as lists
	lists []string
	// name is the names PVE takes for one, and rule says so
	name *regexp.Regexp
	rule string
	// kinds, settings and use say in its tools' descriptions what kinds there are, the settings each needs, and what it is for
	kinds, settings, use string
}

// sdnPartKinds are the parts kept by name, each with tools to make, change and remove one.
var sdnPartKinds = []sdnPartKind{
	{
		tool: "sdn_controller", what: "controller", path: "/cluster/sdn/controllers", list: "/cluster/sdn/controllers?pending=1", key: "controller", kind: "type", applied: true,
		name: regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,62}[a-zA-Z0-9]$`), rule: "letters, digits, - and _, starting with a letter and ending with a letter or digit, 64 at most",
		kinds: "evpn, bgp or isis", settings: "for evpn asn and peers; for bgp and isis the node it runs on, and asn and peers or isis-domain, isis-net and isis-ifaces",
		use: "which routes between the nodes for EVPN zones, or out of the cluster",
	},
	{
		tool: "sdn_ipam", what: "IPAM", path: "/cluster/sdn/ipams", list: "/cluster/sdn/ipams", key: "ipam", kind: "type", secret: "token",
		name: regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9]+$`), rule: "letters and digits, starting with a letter, two at least",
		kinds: "pve for PVE's own, netbox or phpipam", settings: "for netbox and phpipam its url, with its token from secret_file, and for phpipam its section",
		use: "which keeps the addresses a zone hands out, PVE checking it can reach a NetBox or phpIPAM server first",
	},
	{
		tool: "sdn_dns", what: "DNS server", path: "/cluster/sdn/dns", list: "/cluster/sdn/dns", key: "dns", kind: "type", secret: "key",
		name: regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9]+$`), rule: "letters and digits, starting with a letter, two at least",
		kinds: "powerdns", settings: "its url, with its API key from secret_file, and ttl",
		use: "which a zone registers its guests' names with, PVE checking it can reach it first",
	},
	{
		tool: "sdn_fabric", what: "fabric", path: "/cluster/sdn/fabrics/fabric", list: "/cluster/sdn/fabrics/all?pending=1", key: "id", kind: "protocol", applied: true, lists: []string{"redistribute"},
		name: regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,6}[a-zA-Z0-9]$`), rule: "letters, digits and -, two to eight, starting and ending with a letter or digit",
		kinds: "openfabric, ospf or wireguard", settings: "for openfabric and ospf ip_prefix, the addresses its nodes take theirs from, and for ospf area",
		use: "which routes the nodes' own network between them; sdn_fabric_node_set adds each node to it",
	},
}

// sdnFabricNodeLists are a fabric node's settings PVE takes only as lists.
var sdnFabricNodeLists = []string{"interfaces", "peers", "allowed_ips"}

// sdnPartRow is a part of the network kept by name, as it is to be once applied.
type sdnPartRow struct {
	ID       string            `json:"id"              jsonschema:"its name"`
	Type     string            `json:"type"            jsonschema:"its kind: for a controller evpn, bgp or isis; for an IPAM pve, netbox or phpipam; for a DNS server powerdns; for a fabric openfabric, ospf or wireguard"`
	State    string            `json:"state,omitempty" jsonschema:"new, changed or deleted while the change waits for sdn_apply; absent once applied"`
	Settings map[string]string `json:"settings"        jsonschema:"its other settings by PVE's names, a list's items between semicolons; a token or key is never shown"`
	Nodes    []sdnFabricNode   `json:"nodes,omitempty" jsonschema:"for a fabric, the nodes in it"`
}

// sdnFabricNode is a node in a fabric, with the cards and address it routes the fabric over.
type sdnFabricNode struct {
	Node     string            `json:"node"`
	State    string            `json:"state,omitempty" jsonschema:"new, changed or deleted while the change waits for sdn_apply; absent once applied"`
	Settings map[string]string `json:"settings"        jsonschema:"its settings by PVE's names: ip, interfaces and the like"`
}

// sdnPrefixList is a list of address ranges a route map or a fabric matches routes against, each entry tried lowest first.
type sdnPrefixList struct {
	ID      string   `json:"id"`
	State   string   `json:"state,omitempty" jsonschema:"new, changed or deleted while the change waits for sdn_apply; absent once applied"`
	Entries []string `json:"entries"         jsonschema:"each entry as PVE writes it, lowest first: action=permit,prefix=10.0.0.0/8,seq=10"`
}

// sdnRouteMap is a route map: the entries a controller runs each route through, lowest first, by their order.
type sdnRouteMap struct {
	ID      string             `json:"id"`
	Entries []sdnRouteMapEntry `json:"entries" jsonschema:"lowest order first"`
}

// sdnRouteMapEntry is one entry of a route map: what it matches, and what it does to a route it matches.
type sdnRouteMapEntry struct {
	Order    int64             `json:"order"`
	State    string            `json:"state,omitempty" jsonschema:"new, changed or deleted while the change waits for sdn_apply; absent once applied"`
	Settings map[string]string `json:"settings"        jsonschema:"action, match, set, call and exit-action, by PVE's names, a list's items between semicolons"`
}

// sdnPartsOf are the parts of one kind, by name, as they are to be once applied, with a fabric's nodes beside it.
func sdnPartsOf(ctx context.Context, r *registry, k sdnPartKind) ([]sdnPartRow, error) {
	var raw []map[string]json.RawMessage
	var nodes []map[string]json.RawMessage
	if k.tool == "sdn_fabric" {
		var all struct {
			Fabrics []map[string]json.RawMessage `json:"fabrics"`
			Nodes   []map[string]json.RawMessage `json:"nodes"`
		}
		if err := readCall(ctx, r.pve, k.list, &all); err != nil {
			return nil, fmt.Errorf("listing the fabrics: %w", err)
		}
		raw, nodes = all.Fabrics, all.Nodes
	} else if err := readCall(ctx, r.pve, k.list, &raw); err != nil {
		return nil, fmt.Errorf("listing the %ss: %w", k.what, err)
	}

	rows := make([]sdnPartRow, 0, len(raw))
	for _, p := range raw {
		row := sdnPartRow{ID: pendingText(p, k.key), Type: pendingText(p, k.kind)}
		row.State, row.Settings = pendingView(p, k.key, k.kind, k.secret)
		for _, n := range nodes {
			if pendingText(n, "fabric_id") == row.ID {
				node := sdnFabricNode{Node: pendingText(n, "node_id")}
				node.State, node.Settings = pendingView(n, "fabric_id", "node_id", "protocol")
				row.Nodes = append(row.Nodes, node)
			}
		}
		sortedBy(row.Nodes, func(n sdnFabricNode) string { return n.Node })
		rows = append(rows, row)
	}
	sortedBy(rows, func(p sdnPartRow) string { return p.ID })

	return rows, nil
}

// sdnPartNamed is one part of a kind, or an error saying where they are listed when there is none of that name.
func sdnPartNamed(ctx context.Context, r *registry, k sdnPartKind, id string) (*sdnPartRow, error) {
	rows, err := sdnPartsOf(ctx, r, k)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(rows, func(p sdnPartRow) bool { return p.ID == id }); i >= 0 {
		return &rows[i], nil
	}

	return nil, missing{fmt.Errorf("there is no %s %q: sdn_list lists them", k.what, id)}
}

// sdnPrefixLists are the prefix lists, by name, as they are to be once applied.
func sdnPrefixLists(ctx context.Context, r *registry) ([]sdnPrefixList, error) {
	var raw []map[string]json.RawMessage
	if err := readCall(ctx, r.pve, "/cluster/sdn/prefix-lists?pending=1&verbose=1", &raw); err != nil {
		return nil, fmt.Errorf("listing the prefix lists: %w", err)
	}
	rows := make([]sdnPrefixList, 0, len(raw))
	for _, p := range raw {
		row := sdnPrefixList{ID: pendingText(p, "id"), Entries: []string{}}
		state, settings := pendingView(p, "id")
		row.State = state
		if e := settings["entries"]; e != "" {
			row.Entries = strings.Split(e, ";")
		}
		rows = append(rows, row)
	}
	sortedBy(rows, func(p sdnPrefixList) string { return p.ID })

	return rows, nil
}

// sdnRouteMaps are the route maps, by name, each with its entries, as they are to be once applied.
func sdnRouteMaps(ctx context.Context, r *registry) ([]sdnRouteMap, error) {
	var raw []map[string]json.RawMessage
	if err := readCall(ctx, r.pve, "/cluster/sdn/route-maps/entries?pending=1", &raw); err != nil {
		return nil, fmt.Errorf("listing the route maps: %w", err)
	}
	rows := []sdnRouteMap{}
	for _, e := range raw {
		id := pendingText(e, "route-map-id")
		order, _ := strconv.ParseInt(pendingText(e, "order"), 10, 64)
		entry := sdnRouteMapEntry{Order: order}
		entry.State, entry.Settings = pendingView(e, "route-map-id", "order")
		for k, v := range entry.Settings {
			if v == "" {
				delete(entry.Settings, k)
			}
		}

		i := slices.IndexFunc(rows, func(m sdnRouteMap) bool { return m.ID == id })
		if i < 0 {
			rows = append(rows, sdnRouteMap{ID: id})
			i = len(rows) - 1
		}
		rows[i].Entries = append(rows[i].Entries, entry)
	}
	for i := range rows {
		sortedBy(rows[i].Entries, func(e sdnRouteMapEntry) int64 { return e.Order })
	}
	sortedBy(rows, func(m sdnRouteMap) string { return m.ID })

	return rows, nil
}

// sdnPartsOut is what a tool that changes a part kept by name answers: the change, and every part of that kind as it is to be.
type sdnPartsOut struct {
	changed
	Parts []sdnPartRow `json:"parts,omitempty" jsonschema:"every one of its kind once changed, by name; none on a dry run"`
}

// answered fills in the parts of a kind as they are now, and says when the change waits to be applied.
func (o *sdnPartsOut) answered(ctx context.Context, r *registry, k sdnPartKind) error {
	parts, err := sdnPartsOf(ctx, r, k)
	o.Parts = parts
	if k.applied {
		o.noted("it waits until sdn_apply puts it on the nodes")
	}

	return err
}

func registerSDNParts(r *registry) {
	for _, k := range sdnPartKinds {
		registerSDNPart(r, k)
	}
	registerSDNFabricNodes(r)
	registerSDNRouting(r)
	registerSDNAddresses(r)
	registerSDNUndo(r)
}

// sdnPartCreateIn is what making a part kept by name takes.
type sdnPartCreateIn struct {
	ID         string            `json:"id"                    jsonschema:"its name, as the tool's description says PVE takes it"`
	Type       string            `json:"type"                  jsonschema:"its kind, as the tool's description names them"`
	Settings   map[string]string `json:"settings,omitempty"    jsonschema:"its other settings by PVE's names, a list's items between semicolons, as the tool's description names them"`
	SecretFile string            `json:"secret_file,omitempty" jsonschema:"for an IPAM its token, for a DNS server its API key: a file on this machine holding it on one line, kept out of the chat"`
	DryRun     bool              `json:"dry_run,omitempty"     jsonschema:"say what would be made and make nothing"`
}

// sdnPartUpdateIn is what changing a part kept by name takes.
type sdnPartUpdateIn struct {
	ID         string            `json:"id"                    jsonschema:"its name, as sdn_list gives it"`
	Settings   map[string]string `json:"settings,omitempty"    jsonschema:"settings to set, by PVE's names, a list's items between semicolons, as sdn_list gives them"`
	Remove     []string          `json:"remove,omitempty"      jsonschema:"settings to take away, by name"`
	SecretFile string            `json:"secret_file,omitempty" jsonschema:"for an IPAM a new token, for a DNS server a new API key: a file on this machine holding it on one line"`
	DryRun     bool              `json:"dry_run,omitempty"     jsonschema:"say what would change and change nothing"`
}

// sdnPartDeleteIn is what removing a part kept by name takes.
type sdnPartDeleteIn struct {
	ID      string `json:"id"                jsonschema:"its name, as sdn_list gives it"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
}

// registerSDNPart registers the tools that make, change and remove one kind of part kept by name.
func registerSDNPart(r *registry, k sdnPartKind) {
	when := " It is on the nodes once sdn_apply."
	if !k.applied {
		when = " It is used at once, with no sdn_apply."
	}

	add(r, writeTool, &mcp.Tool{
		Name:        k.tool + "_create",
		Description: fmt.Sprintf("Make a %s of the software-defined network, %s. Its name is %s; its type %s; settings by PVE's names, %s.%s One of that name already there is left as it is.", k.what, k.use, k.rule, k.kinds, k.settings, when),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnPartCreateIn) (*mcp.CallToolResult, sdnPartsOut, error) {
		out := sdnPartsOut{Changes: []string{}, DryRun: in.DryRun}
		switch {
		case !k.name.MatchString(in.ID):
			return nil, out, fmt.Errorf("%q is not a name PVE takes for a %s: %s", in.ID, k.what, k.rule)
		case in.Type == "":
			return nil, out, fmt.Errorf("type is required: %s", k.kinds)
		case k.secret == "" && in.SecretFile != "":
			return nil, out, fmt.Errorf("a %s holds no secret: secret_file is for an IPAM's token or a DNS server's key", k.what)
		}
		switch _, err := sdnPartNamed(ctx, r, k, in.ID); {
		case err == nil:
			out.noted("nothing needed doing: the %s %s is already there, and %s_update changes it", k.what, in.ID, k.tool)
			err = out.answered(ctx, r, k)

			return nil, out, err
		case !isMissing(err):
			return nil, out, err
		}

		send, err := merged(in.Settings, map[string]string{k.key: in.ID, k.kind: in.Type})
		if err != nil {
			return nil, out, err
		}
		out.did("would make the %s %s %s, with %s", "made the %s %s %s, with %s", in.Type, k.what, in.ID, settingsSaid(send))
		if err := out.fromFile(send, k.secret, in.SecretFile); err != nil || in.DryRun {
			return nil, out, err
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, k.path, sdnBody(send, k.lists...), nil); err != nil {
			return nil, out, fmt.Errorf("making the %s %s: %w", k.what, in.ID, err)
		}

		err = out.answered(ctx, r, k)

		return nil, out, err
	})

	add(r, writeTool, &mcp.Tool{
		Name:        k.tool + "_update",
		Description: fmt.Sprintf("Change a %s of the software-defined network by PVE's names for its settings, or give it a new secret from a file. Each change is said with what it was.%s", k.what, when),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnPartUpdateIn) (*mcp.CallToolResult, sdnPartsOut, error) {
		out := sdnPartsOut{Changes: []string{}, DryRun: in.DryRun}
		given, err := merged(in.Settings, nil)
		switch {
		case err != nil:
			return nil, out, err
		case len(given) == 0 && len(in.Remove) == 0 && in.SecretFile == "":
			return nil, out, errors.New("give settings to set, remove to take away, or a secret file")
		case k.secret == "" && in.SecretFile != "":
			return nil, out, fmt.Errorf("a %s holds no secret: secret_file is for an IPAM's token or a DNS server's key", k.what)
		}
		if _, err := sdnPartNamed(ctx, r, k, in.ID); err != nil {
			return nil, out, err
		}
		path := k.path + "/" + url.PathEscape(in.ID)
		have, err := entryAt(ctx, r, path)
		if err != nil {
			return nil, out, fmt.Errorf("reading the %s %s: %w", k.what, in.ID, err)
		}

		send, err := out.changesTo(have, given, in.Remove)
		if err != nil {
			return nil, out, err
		}
		if err := out.fromFile(send, k.secret, in.SecretFile); err != nil {
			return nil, out, err
		}
		if len(send) == 0 {
			out.noted("nothing needed doing: the %s %s is already as asked", k.what, in.ID)
			err = out.answered(ctx, r, k)

			return nil, out, err
		}
		if in.DryRun {
			return nil, out, nil
		}

		withDigest(send, have)
		// a fabric is changed only with its protocol named, which PVE reads to know its settings
		if k.kind == "protocol" {
			send["protocol"] = have["protocol"]
		}
		if err := settingsCall(ctx, r.pve, http.MethodPut, path, sdnBody(send, k.lists...), nil); err != nil {
			return nil, out, fmt.Errorf("changing the %s %s: %w", k.what, in.ID, err)
		}

		err = out.answered(ctx, r, k)

		return nil, out, err
	})

	gone := ", from the nodes once sdn_apply"
	if !k.applied {
		gone = ", at once"
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        k.tool + "_delete",
		Description: fmt.Sprintf("Remove a %s of the software-defined network%s; PVE refuses one a zone or another part still uses, and says which. Without confirm the answer says what would go and removes nothing.", k.what, gone),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sdnPartDeleteIn) (*mcp.CallToolResult, sdnDeleteOut, error) {
		out := sdnDeleteOut{Name: in.ID}
		have, err := sdnPartNamed(ctx, r, k, in.ID)
		if err != nil {
			return nil, out, err
		}
		nodes := ""
		if len(have.Nodes) > 0 {
			nodes = fmt.Sprintf(" and its %d nodes", len(have.Nodes))
		}

		out.goes("the %s %s %s%s%s", have.Type, k.what, in.ID, nodes, gone)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, k.path+"/"+url.PathEscape(in.ID), nil); err != nil {
			return nil, out, fmt.Errorf("removing the %s %s: %w", k.what, in.ID, err)
		}
		out.done()
		if k.applied {
			out.Note = "it goes from the nodes once sdn_apply"
		}

		return nil, out, nil
	})
}

// fabricKind is the kind fabrics are among the parts kept by name.
func fabricKind() sdnPartKind {
	return sdnPartKinds[slices.IndexFunc(sdnPartKinds, func(k sdnPartKind) bool { return k.tool == "sdn_fabric" })]
}

func registerSDNFabricNodes(r *registry) {
	type fabricNodeSetIn struct {
		Fabric     string            `json:"fabric"               jsonschema:"the fabric, by name, as sdn_list gives it"`
		Node       string            `json:"node"                 jsonschema:"the node: one of the cluster's, or for wireguard a peer outside it"`
		IP         string            `json:"ip,omitempty"         jsonschema:"the node's address in the fabric, inside the fabric's ip_prefix: 10.250.0.1"`
		Interfaces []string          `json:"interfaces,omitempty" jsonschema:"the cards it routes the fabric over, each by PVE's names: name=enp0s4, or name=enp0s4,ip=10.250.1.1/31"`
		Settings   map[string]string `json:"settings,omitempty"   jsonschema:"any other settings by PVE's names: ip6, and for wireguard role, endpoint and public_key"`
		DryRun     bool              `json:"dry_run,omitempty"    jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "sdn_fabric_node_set",
		Description: "Add a node to a fabric of the software-defined network, or change how it is in it: its address there and the cards it routes the fabric over. Each change is said with what it was; it is on the nodes once sdn_apply.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in fabricNodeSetIn) (*mcp.CallToolResult, sdnPartsOut, error) {
		out := sdnPartsOut{Changes: []string{}, DryRun: in.DryRun}
		given := map[string]string{}
		if in.IP != "" {
			given["ip"] = in.IP
		}
		if len(in.Interfaces) > 0 {
			given["interfaces"] = strings.Join(in.Interfaces, ";")
		}
		given, err := merged(in.Settings, given)
		if err != nil {
			return nil, out, err
		}
		k := fabricKind()
		fabric, err := sdnPartNamed(ctx, r, k, in.Fabric)
		if err != nil {
			return nil, out, err
		}

		i := slices.IndexFunc(fabric.Nodes, func(n sdnFabricNode) bool { return n.Node == in.Node })
		if i < 0 {
			if in.Node == "" {
				return nil, out, errors.New("node is required: the node to add to the fabric")
			}
			given["node_id"], given["protocol"] = in.Node, fabric.Type
			out.did("would add %s to the fabric %s, with %s", "added %s to the fabric %s, with %s", in.Node, in.Fabric, settingsSaid(given))
			if in.DryRun {
				return nil, out, nil
			}
			if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/sdn/fabrics/node/"+url.PathEscape(in.Fabric), sdnBody(given, sdnFabricNodeLists...), nil); err != nil {
				return nil, out, fmt.Errorf("adding %s to the fabric %s: %w", in.Node, in.Fabric, err)
			}

			err = out.answered(ctx, r, k)

			return nil, out, err
		}

		path := "/cluster/sdn/fabrics/node/" + url.PathEscape(in.Fabric) + "/" + url.PathEscape(in.Node)
		have, err := entryAt(ctx, r, path)
		if err != nil {
			return nil, out, fmt.Errorf("reading %s in the fabric %s: %w", in.Node, in.Fabric, err)
		}
		if len(given) == 0 {
			return nil, out, errors.New("give ip, interfaces or settings to change")
		}
		send, err := out.changesTo(have, given, nil)
		switch {
		case err != nil:
			return nil, out, err
		case len(send) == 0:
			out.noted("nothing needed doing: %s is already in the fabric %s as asked", in.Node, in.Fabric)
			err = out.answered(ctx, r, k)

			return nil, out, err
		case in.DryRun:
			return nil, out, nil
		}

		withDigest(send, have)
		send["protocol"] = fabric.Type
		if err := settingsCall(ctx, r.pve, http.MethodPut, path, sdnBody(send, sdnFabricNodeLists...), nil); err != nil {
			return nil, out, fmt.Errorf("changing %s in the fabric %s: %w", in.Node, in.Fabric, err)
		}

		err = out.answered(ctx, r, k)

		return nil, out, err
	})

	type fabricNodeDeleteIn struct {
		Fabric  string `json:"fabric"            jsonschema:"the fabric, by name, as sdn_list gives it"`
		Node    string `json:"node"              jsonschema:"the node, as sdn_list gives it among the fabric's"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"take it out: without this the answer says what would go and removes nothing"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "sdn_fabric_node_delete",
		Description: "Take a node out of a fabric of the software-defined network; it stops routing the fabric once sdn_apply. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in fabricNodeDeleteIn) (*mcp.CallToolResult, sdnDeleteOut, error) {
		out := sdnDeleteOut{Name: in.Node}
		fabric, err := sdnPartNamed(ctx, r, fabricKind(), in.Fabric)
		if err != nil {
			return nil, out, err
		}
		if !slices.ContainsFunc(fabric.Nodes, func(n sdnFabricNode) bool { return n.Node == in.Node }) {
			return nil, out, fmt.Errorf("the fabric %s has no node %q: it has %s", in.Fabric, in.Node, cmp.Or(strings.Join(fabricNodeNames(fabric.Nodes), ", "), "none"))
		}

		out.goes("%s from the fabric %s, once sdn_apply", in.Node, in.Fabric)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, "/cluster/sdn/fabrics/node/"+url.PathEscape(in.Fabric)+"/"+url.PathEscape(in.Node), nil); err != nil {
			return nil, out, fmt.Errorf("taking %s out of the fabric %s: %w", in.Node, in.Fabric, err)
		}
		out.done()
		out.Note = "it goes from the nodes once sdn_apply"

		return nil, out, nil
	})
}

// fabricNodeNames are the names of a fabric's nodes.
func fabricNodeNames(nodes []sdnFabricNode) []string {
	names := make([]string, 0, len(nodes))
	for _, n := range nodes {
		names = append(names, n.Node)
	}

	return names
}

// prefixEntry is one entry of a prefix list, as a tool takes it.
type prefixEntry struct {
	Seq    int64  `json:"seq,omitempty" jsonschema:"its place, lowest tried first: 10, 20 and so on in the order given unless given"`
	Action string `json:"action"        jsonschema:"permit or deny"`
	Prefix string `json:"prefix"        jsonschema:"the addresses it matches, as CIDR: 10.0.0.0/8"`
	GE     int64  `json:"ge,omitempty"  jsonschema:"match only routes at least this long"`
	LE     int64  `json:"le,omitempty"  jsonschema:"match routes up to this long, not only the prefix itself"`
}

// prefixText is an entry as PVE writes it, its parts in one order so two are compared as text.
func prefixText(e map[string]string) string {
	parts := []string{}
	for _, k := range []string{"action", "prefix", "ge", "le", "seq"} {
		if e[k] != "" {
			parts = append(parts, k+"="+e[k])
		}
	}

	return strings.Join(parts, ",")
}

// prefixParts is an entry PVE wrote, by its parts.
func prefixParts(text string) map[string]string {
	out := map[string]string{}
	for part := range strings.SplitSeq(text, ",") {
		if k, v, ok := strings.Cut(part, "="); ok {
			out[k] = v
		}
	}

	return out
}

// prefixEntries are the entries given as PVE writes them, each without a place given placed ten after the one before.
func prefixEntries(given []prefixEntry) ([]string, error) {
	out := make([]string, 0, len(given))
	seen := map[int64]bool{}
	next := int64(10)
	for _, e := range given {
		if e.Action != "permit" && e.Action != "deny" {
			return nil, fmt.Errorf("an entry's action %q is not permit or deny", e.Action)
		}
		if _, err := netip.ParsePrefix(e.Prefix); err != nil {
			return nil, fmt.Errorf("the entry %s %q is not addresses written as CIDR", e.Action, e.Prefix)
		}
		if e.Seq == 0 {
			e.Seq = next
		}
		if seen[e.Seq] {
			return nil, fmt.Errorf("two entries are given the place %d", e.Seq)
		}
		seen[e.Seq], next = true, (e.Seq/10+1)*10

		parts := map[string]string{"action": e.Action, "prefix": e.Prefix, "seq": strconv.FormatInt(e.Seq, 10)}
		if e.GE > 0 {
			parts["ge"] = strconv.FormatInt(e.GE, 10)
		}
		if e.LE > 0 {
			parts["le"] = strconv.FormatInt(e.LE, 10)
		}
		out = append(out, prefixText(parts))
	}

	return out, nil
}

func registerSDNRouting(r *registry) {
	type prefixListSetIn struct {
		ID      string        `json:"id"                jsonschema:"the prefix list's name: letters, digits, - and _"`
		Entries []prefixEntry `json:"entries"           jsonschema:"every entry it is to hold, lowest place first; none leaves it empty"`
		DryRun  bool          `json:"dry_run,omitempty" jsonschema:"say what would change and change nothing"`
	}
	type prefixListOut struct {
		changed
		PrefixLists []sdnPrefixList `json:"prefix_lists,omitempty" jsonschema:"every prefix list once changed, by name; none on a dry run"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "sdn_prefix_list_set",
		Description: "Make a prefix list of the software-defined network, the address ranges a route map or a fabric matches routes against, or give one these entries in place of its own. Each entry added or taken away is said; it is on the nodes once sdn_apply.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in prefixListSetIn) (*mcp.CallToolResult, prefixListOut, error) {
		out := prefixListOut{Changes: []string{}, DryRun: in.DryRun}
		if in.ID == "" {
			return nil, out, errors.New("id is required: the prefix list's name")
		}
		want, err := prefixEntries(in.Entries)
		if err != nil {
			return nil, out, err
		}
		lists, err := sdnPrefixLists(ctx, r)
		if err != nil {
			return nil, out, err
		}

		body := map[string]any{"entries": want}
		i := slices.IndexFunc(lists, func(p sdnPrefixList) bool { return p.ID == in.ID })
		if i < 0 {
			out.did("would make the prefix list %s, with %d entries", "made the prefix list %s, with %d entries", in.ID, len(want))
			if in.DryRun {
				return nil, out, nil
			}
			body["id"] = in.ID
			if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/sdn/prefix-lists", body, nil); err != nil {
				return nil, out, fmt.Errorf("making the prefix list %s: %w", in.ID, err)
			}
		} else {
			have := make([]string, 0, len(lists[i].Entries))
			for _, e := range lists[i].Entries {
				have = append(have, prefixText(prefixParts(e)))
			}
			for _, e := range have {
				if !slices.Contains(want, e) {
					out.did("would take away the entry %s", "took away the entry %s", e)
				}
			}
			for _, e := range want {
				if !slices.Contains(have, e) {
					out.did("would add the entry %s", "added the entry %s", e)
				}
			}
			if len(out.Changes) == 0 {
				out.noted("nothing needed doing: the prefix list %s already holds those entries", in.ID)
				out.PrefixLists = lists

				return nil, out, nil
			}
			if in.DryRun {
				return nil, out, nil
			}
			// an empty list is sent as the entries taken away, as PVE refuses an empty list of them
			if len(want) == 0 {
				body = map[string]any{"delete": []string{"entries"}}
			}
			if err := settingsCall(ctx, r.pve, http.MethodPut, "/cluster/sdn/prefix-lists/"+url.PathEscape(in.ID), body, nil); err != nil {
				return nil, out, fmt.Errorf("changing the prefix list %s: %w", in.ID, err)
			}
		}

		out.noted("it waits until sdn_apply puts it on the nodes")
		out.PrefixLists, err = sdnPrefixLists(ctx, r)

		return nil, out, err
	})

	type prefixListDeleteIn struct {
		ID      string `json:"id"                jsonschema:"the prefix list's name, as sdn_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "sdn_prefix_list_delete",
		Description: "Remove a prefix list of the software-defined network, from the nodes once sdn_apply; PVE refuses one a route map or fabric still uses, and says which. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in prefixListDeleteIn) (*mcp.CallToolResult, sdnDeleteOut, error) {
		out := sdnDeleteOut{Name: in.ID}
		lists, err := sdnPrefixLists(ctx, r)
		if err != nil {
			return nil, out, err
		}
		i := slices.IndexFunc(lists, func(p sdnPrefixList) bool { return p.ID == in.ID })
		if i < 0 {
			return nil, out, fmt.Errorf("there is no prefix list %q: sdn_list lists them", in.ID)
		}

		out.goes("the prefix list %s and its %d entries, from the nodes once sdn_apply", in.ID, len(lists[i].Entries))
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, "/cluster/sdn/prefix-lists/"+url.PathEscape(in.ID), nil); err != nil {
			return nil, out, fmt.Errorf("removing the prefix list %s: %w", in.ID, err)
		}
		out.done()
		out.Note = "it goes from the nodes once sdn_apply"

		return nil, out, nil
	})

	type routeMapSetIn struct {
		RouteMap   string   `json:"route_map"             jsonschema:"the route map's name, letters, digits and -, which its first entry makes"`
		Order      int64    `json:"order"                 jsonschema:"the entry's place in it, lowest run first: 10"`
		Action     string   `json:"action"                jsonschema:"permit to take a route it matches, deny to drop it"`
		Match      []string `json:"match,omitempty"       jsonschema:"what a route must match, each by PVE's names: key=ip-address-prefix-list,value=lab; every route unless given"`
		Set        []string `json:"set,omitempty"         jsonschema:"what is done to a route it takes, each by PVE's names: key=local-preference,value=200"`
		Call       string   `json:"call,omitempty"        jsonschema:"another route map to run a route it takes through"`
		ExitAction string   `json:"exit_action,omitempty" jsonschema:"what follows a route it takes: next to go on to the next entry, or an entry's order to go to"`
		DryRun     bool     `json:"dry_run,omitempty"     jsonschema:"say what would change and change nothing"`
	}
	type routeMapOut struct {
		changed
		RouteMaps []sdnRouteMap `json:"route_maps,omitempty" jsonschema:"every route map once changed, by name; none on a dry run"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "sdn_route_map_set",
		Description: "Make or replace an entry of a route map of the software-defined network, which a controller runs routes through: what it matches, whether it takes or drops them, and what it sets on those it takes. The entry becomes the one given; it is on the nodes once sdn_apply.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in routeMapSetIn) (*mcp.CallToolResult, routeMapOut, error) {
		out := routeMapOut{Changes: []string{}, DryRun: in.DryRun}
		switch {
		case in.RouteMap == "":
			return nil, out, errors.New("route_map is required: the route map's name")
		case in.Order <= 0:
			return nil, out, errors.New("order is required: the entry's place in the route map, as 10")
		case in.Action != "permit" && in.Action != "deny":
			return nil, out, fmt.Errorf("action %q is not permit or deny", in.Action)
		}
		given := map[string]string{"action": in.Action, "match": strings.Join(in.Match, ";"), "set": strings.Join(in.Set, ";"), "call": in.Call, "exit-action": in.ExitAction}
		maps.DeleteFunc(given, func(_, v string) bool { return v == "" })
		routeMaps, err := sdnRouteMaps(ctx, r)
		if err != nil {
			return nil, out, err
		}

		var have map[string]string
		if i := slices.IndexFunc(routeMaps, func(m sdnRouteMap) bool { return m.ID == in.RouteMap }); i >= 0 {
			if j := slices.IndexFunc(routeMaps[i].Entries, func(e sdnRouteMapEntry) bool { return e.Order == in.Order }); j >= 0 {
				have = routeMaps[i].Entries[j].Settings
			}
		}

		if have == nil {
			out.did("would add the entry %d to the route map %s, with %s", "added the entry %d to the route map %s, with %s", in.Order, in.RouteMap, settingsSaid(given))
			if in.DryRun {
				return nil, out, nil
			}
			body := sdnBody(given, "match", "set")
			body["route-map-id"], body["order"] = in.RouteMap, in.Order
			if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/sdn/route-maps/entries", body, nil); err != nil {
				return nil, out, fmt.Errorf("adding the entry %d to the route map %s: %w", in.Order, in.RouteMap, err)
			}
		} else {
			// the entry becomes the one given, so what it has and was not given is taken away
			remove := []string{}
			for k := range have {
				if _, kept := given[k]; !kept {
					remove = append(remove, k)
				}
			}
			slices.Sort(remove)
			var send map[string]string
			send, err = out.changesTo(have, given, remove)
			switch {
			case err != nil:
				return nil, out, err
			case len(send) == 0:
				out.noted("nothing needed doing: the entry %d of the route map %s is already as asked", in.Order, in.RouteMap)
				out.RouteMaps = routeMaps

				return nil, out, nil
			case in.DryRun:
				return nil, out, nil
			}
			body := sdnBody(send, "match", "set")
			if d, ok := send["delete"]; ok {
				body["delete"] = strings.Split(d, ",")
			}
			if err := settingsCall(ctx, r.pve, http.MethodPut, "/cluster/sdn/route-maps/entries/"+url.PathEscape(in.RouteMap)+"/entry/"+strconv.FormatInt(in.Order, 10), body, nil); err != nil {
				return nil, out, fmt.Errorf("changing the entry %d of the route map %s: %w", in.Order, in.RouteMap, err)
			}
		}

		out.noted("it waits until sdn_apply puts it on the nodes")
		out.RouteMaps, err = sdnRouteMaps(ctx, r)

		return nil, out, err
	})

	type routeMapDeleteIn struct {
		RouteMap string `json:"route_map"         jsonschema:"the route map, by name, as sdn_list gives it"`
		Order    int64  `json:"order,omitempty"   jsonschema:"the entry to remove; every entry, and so the route map, unless given"`
		Confirm  bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "sdn_route_map_delete",
		Description: "Remove an entry of a route map of the software-defined network, or every entry and so the route map, from the nodes once sdn_apply. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in routeMapDeleteIn) (*mcp.CallToolResult, sdnDeleteOut, error) {
		out := sdnDeleteOut{Name: in.RouteMap}
		routeMaps, err := sdnRouteMaps(ctx, r)
		if err != nil {
			return nil, out, err
		}
		i := slices.IndexFunc(routeMaps, func(m sdnRouteMap) bool { return m.ID == in.RouteMap })
		if i < 0 {
			return nil, out, fmt.Errorf("there is no route map %q: sdn_list lists them", in.RouteMap)
		}

		orders := []int64{}
		for _, e := range routeMaps[i].Entries {
			if in.Order == 0 || e.Order == in.Order {
				orders = append(orders, e.Order)
				out.goes("the entry %d of the route map %s, with %s, once sdn_apply", e.Order, in.RouteMap, settingsSaid(e.Settings))
			}
		}
		if len(orders) == 0 {
			return nil, out, fmt.Errorf("the route map %s has no entry %d", in.RouteMap, in.Order)
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		for _, order := range orders {
			if err := deleteCall(ctx, r.pve, "/cluster/sdn/route-maps/entries/"+url.PathEscape(in.RouteMap)+"/entry/"+strconv.FormatInt(order, 10), nil); err != nil {
				return nil, out, fmt.Errorf("removing the entry %d of the route map %s: %w", order, in.RouteMap, err)
			}
		}
		out.done()
		out.Note = "it goes from the nodes once sdn_apply"

		return nil, out, nil
	})
}

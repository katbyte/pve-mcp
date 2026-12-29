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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// PVE's firewalls: the cluster's, which holds its security groups, aliases and IP sets, each node's, each guest's, and each vnet's.

// firewallAt names one firewall: the cluster's when nothing is named.
type firewallAt struct {
	Node  string `json:"node,omitempty"  jsonschema:"a node's own firewall, by name; with none of node, guest, vnet and group, the cluster's"`
	Guest string `json:"guest,omitempty" jsonschema:"a guest's own firewall, by name or id"`
	Vnet  string `json:"vnet,omitempty"  jsonschema:"a vnet's own firewall, of forward rules for what crosses it, by name"`
	Group string `json:"group,omitempty" jsonschema:"a security group of the cluster's, whose rules a rule of type group takes up elsewhere"`
}

// firewallPlace is where one firewall is kept: its path, where its rules are, its kind and what it is called.
type firewallPlace struct {
	path, rules, kind, name string
}

// place is where the firewall named is, and an error when more than one is named or the one named is not there.
func (at firewallAt) place(ctx context.Context, r *registry) (firewallPlace, error) {
	named := 0
	for _, s := range []string{at.Node, at.Guest, at.Vnet, at.Group} {
		if s != "" {
			named++
		}
	}

	switch {
	case named > 1:
		return firewallPlace{}, errors.New("name one of node, guest, vnet and group, or none for the cluster's firewall")
	case at.Node != "":
		if err := nodeInCluster(ctx, r, at.Node); err != nil {
			return firewallPlace{}, err
		}
		p := "/nodes/" + url.PathEscape(at.Node) + "/firewall"

		return firewallPlace{path: p, rules: p + "/rules", kind: "node", name: at.Node + "'s firewall"}, nil
	case at.Guest != "":
		g, err := findGuest(ctx, r, at.Guest)
		if err != nil {
			return firewallPlace{}, err
		}
		p := guestPath(g) + "/firewall"

		return firewallPlace{path: p, rules: p + "/rules", kind: "guest", name: g.named() + "'s firewall"}, nil
	case at.Vnet != "":
		if _, err := zoneOf(ctx, r, at.Vnet); err != nil {
			return firewallPlace{}, err
		}
		p := "/cluster/sdn/vnets/" + url.PathEscape(at.Vnet) + "/firewall"

		return firewallPlace{path: p, rules: p + "/rules", kind: "vnet", name: "the vnet " + at.Vnet + "'s firewall"}, nil
	case at.Group != "":
		all, err := entries(ctx, r, "/cluster/firewall/groups", "group")
		if err != nil {
			return firewallPlace{}, fmt.Errorf("listing the security groups: %w", err)
		}
		if all[at.Group] == nil {
			return firewallPlace{}, fmt.Errorf("there is no security group %q: firewall_get lists them", at.Group)
		}
		p := "/cluster/firewall/groups/" + url.PathEscape(at.Group)

		return firewallPlace{path: p, rules: p, kind: "group", name: "the security group " + at.Group}, nil
	}

	return firewallPlace{path: "/cluster/firewall", rules: "/cluster/firewall/rules", kind: "cluster", name: "the cluster's firewall"}, nil
}

// firewallRule is one rule of a firewall; rules are tried in order and the first that matches decides.
type firewallRule struct {
	Pos      int64  `json:"pos"                 jsonschema:"its place, from 0 at the top"`
	Type     string `json:"type"                jsonschema:"in, out, forward, or group for a security group's rules taken up here"`
	Action   string `json:"action"              jsonschema:"ACCEPT, DROP or REJECT, or for type group the group's name"`
	Macro    string `json:"macro,omitempty"     jsonschema:"a ready-made set of protocols and ports, as SSH or HTTPS"`
	Source   string `json:"source,omitempty"    jsonschema:"where what it matches comes from: an address, a network, an alias, or +an IP set"`
	Dest     string `json:"dest,omitempty"      jsonschema:"where what it matches goes to, written as source is"`
	Proto    string `json:"proto,omitempty"     jsonschema:"the protocol, as tcp, udp or icmp"`
	Dport    string `json:"dport,omitempty"     jsonschema:"the ports it goes to, as 22 or 8000:8100"`
	Sport    string `json:"sport,omitempty"     jsonschema:"the ports it comes from"`
	Iface    string `json:"iface,omitempty"     jsonschema:"the network card it is for, as net0"`
	IcmpType string `json:"icmp_type,omitempty" jsonschema:"for icmp, the kind of message"`
	Log      string `json:"log,omitempty"       jsonschema:"how what it matches is logged; nolog for not at all"`
	Enabled  bool   `json:"enabled"`
	Comment  string `json:"comment,omitempty"`
}

// ruleMatch are the settings that say what a rule matches and does, which two rules share when they are the same rule.
var ruleMatch = []string{"type", "action", "macro", "source", "dest", "proto", "dport", "sport", "iface", "icmp-type"}

func ruleOf(s map[string]string) firewallRule {
	pos, _ := strconv.ParseInt(s["pos"], 10, 64)

	return firewallRule{Pos: pos, Type: s["type"], Action: s["action"], Macro: s["macro"], Source: s["source"], Dest: s["dest"], Proto: s["proto"], Dport: s["dport"], Sport: s["sport"], Iface: s["iface"], IcmpType: s["icmp-type"], Log: s["log"], Enabled: s["enable"] == "1", Comment: s["comment"]}
}

// said is a rule in a few words: "rule 2, in ACCEPT tcp 22 from +admins".
func (f firewallRule) said() string {
	parts := []string{fmt.Sprintf("rule %d, %s %s", f.Pos, f.Type, f.Action)}
	for _, p := range []struct{ before, v string }{{"", f.Macro}, {"", f.Proto}, {"port ", f.Dport}, {"from ", f.Source}, {"to ", f.Dest}, {"on ", f.Iface}} {
		if p.v != "" {
			parts = append(parts, p.before+p.v)
		}
	}
	if !f.Enabled {
		parts = append(parts, "switched off")
	}

	return strings.Join(parts, " ")
}

// rulesAt are a firewall's rules, in order, each as its settings by PVE's names.
func rulesAt(ctx context.Context, r *registry, at firewallPlace) ([]map[string]string, error) {
	var raw []map[string]json.RawMessage
	if err := readCall(ctx, r.pve, at.rules, &raw); err != nil {
		return nil, fmt.Errorf("reading %s's rules: %w", at.name, err)
	}
	out := make([]map[string]string, 0, len(raw))
	for _, item := range raw {
		out = append(out, settingsOf(item))
	}
	slices.SortFunc(out, func(a, b map[string]string) int { return cmp.Compare(ruleOf(a).Pos, ruleOf(b).Pos) })

	return out, nil
}

// ruleRows are a firewall's rules as answered.
func ruleRows(ctx context.Context, r *registry, at firewallPlace) ([]firewallRule, error) {
	rules, err := rulesAt(ctx, r, at)
	rows := make([]firewallRule, 0, len(rules))
	for _, s := range rules {
		rows = append(rows, ruleOf(s))
	}

	return rows, err
}

// firewallAlias is a name for an address or network, which rules take in its place.
type firewallAlias struct {
	Name    string `json:"name"`
	CIDR    string `json:"cidr"              jsonschema:"the address or network it names"`
	Comment string `json:"comment,omitempty"`
}

// firewallIPSet is a set of addresses and networks a rule takes as +name.
type firewallIPSet struct {
	Name    string            `json:"name"`
	Comment string            `json:"comment,omitempty"`
	Entries []firewallIPEntry `json:"entries"`
}

// firewallIPEntry is an address or network in an IP set.
type firewallIPEntry struct {
	CIDR    string `json:"cidr"`
	Except  bool   `json:"except,omitempty"  jsonschema:"taken out of the set: an address in it is not matched, though a wider entry holds it"`
	Comment string `json:"comment,omitempty"`
}

// firewallGroup is one of the cluster's security groups, rules kept together for rules of type group to take up.
type firewallGroup struct {
	Group   string `json:"group"`
	Comment string `json:"comment,omitempty"`
	Rules   int    `json:"rules"             jsonschema:"how many rules it holds, which firewall_get with group lists"`
}

// aliasesAt are a firewall's aliases by name.
func aliasesAt(ctx context.Context, r *registry, at firewallPlace) ([]firewallAlias, error) {
	all, err := entries(ctx, r, at.path+"/aliases", "name")
	if err != nil {
		return nil, fmt.Errorf("reading %s's aliases: %w", at.name, err)
	}
	rows := make([]firewallAlias, 0, len(all))
	for _, name := range slices.Sorted(maps.Keys(all)) {
		rows = append(rows, firewallAlias{Name: name, CIDR: all[name]["cidr"], Comment: all[name]["comment"]})
	}

	return rows, nil
}

// ipsetsAt are a firewall's IP sets by name, each with its entries.
func ipsetsAt(ctx context.Context, r *registry, at firewallPlace) ([]firewallIPSet, error) {
	all, err := entries(ctx, r, at.path+"/ipset", "name")
	if err != nil {
		return nil, fmt.Errorf("reading %s's IP sets: %w", at.name, err)
	}
	rows := make([]firewallIPSet, 0, len(all))
	for _, name := range slices.Sorted(maps.Keys(all)) {
		set, err := entries(ctx, r, at.path+"/ipset/"+url.PathEscape(name), "cidr")
		if err != nil {
			return nil, fmt.Errorf("reading the IP set %s: %w", name, err)
		}
		row := firewallIPSet{Name: name, Comment: all[name]["comment"], Entries: []firewallIPEntry{}}
		for _, cidr := range slices.Sorted(maps.Keys(set)) {
			row.Entries = append(row.Entries, firewallIPEntry{CIDR: cidr, Except: set[cidr]["nomatch"] == "1", Comment: set[cidr]["comment"]})
		}
		rows = append(rows, row)
	}

	return rows, nil
}

// groupsOfFirewall are the cluster's security groups by name.
func groupsOfFirewall(ctx context.Context, r *registry) ([]firewallGroup, error) {
	all, err := entries(ctx, r, "/cluster/firewall/groups", "group")
	if err != nil {
		return nil, fmt.Errorf("listing the security groups: %w", err)
	}
	rows := make([]firewallGroup, 0, len(all))
	for _, name := range slices.Sorted(maps.Keys(all)) {
		rules, err := rulesAt(ctx, r, firewallPlace{rules: "/cluster/firewall/groups/" + url.PathEscape(name), name: "the security group " + name})
		if err != nil {
			return nil, err
		}
		rows = append(rows, firewallGroup{Group: name, Comment: all[name]["comment"], Rules: len(rules)})
	}

	return rows, nil
}

// firewallMacro is a macro a rule can take in place of its ports: one service's, as SSH or HTTP.
type firewallMacro struct {
	Macro       string `json:"macro"`
	Description string `json:"description,omitempty"`
}

// firewallName is an alias or IP set a rule can take as its source or dest.
type firewallName struct {
	Name    string `json:"name"              jsonschema:"as a rule takes it: an alias by its name, an IP set as +name; dc/ or guest/ before it says whose"`
	Type    string `json:"type"              jsonschema:"alias or ipset"`
	Scope   string `json:"scope,omitempty"   jsonschema:"whose it is: dc for the cluster's, guest for the guest's own"`
	Comment string `json:"comment,omitempty"`
}

// namesOf are the macros a firewall's rules can take, and the aliases and IP sets they can name: the cluster's, and a guest's own beside them.
func namesOf(ctx context.Context, r *registry, at firewallPlace) ([]firewallMacro, []firewallName, error) {
	macros, err := r.pve.GetClusterFirewallMacros(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("listing the firewall's macros: %w", err)
	}
	rows := make([]firewallMacro, 0, len(macros.Answer))
	for _, m := range macros.Answer {
		rows = append(rows, firewallMacro{Macro: m.Macro, Description: m.Descr})
	}
	sortedBy(rows, func(m firewallMacro) string { return m.Macro })

	path := "/cluster/firewall/refs"
	if at.kind == "guest" {
		path = at.path + "/refs"
	}
	var refs []struct {
		Ref, Name, Type, Scope, Comment string
	}
	if err := readCall(ctx, r.pve, path, &refs); err != nil {
		return nil, nil, fmt.Errorf("listing the names %s's rules can take: %w", at.name, err)
	}
	names := make([]firewallName, 0, len(refs))
	for _, n := range refs {
		names = append(names, firewallName{Name: n.Ref, Type: n.Type, Scope: n.Scope, Comment: n.Comment})
	}
	sortedBy(names, func(n firewallName) string { return n.Name })

	return rows, names, nil
}

// firewallOut is what a tool that changes a firewall answers: what changed, and the firewall's rules or settings once it has.
type firewallOut struct {
	changed
	Firewall string            `json:"firewall"          jsonschema:"which firewall"`
	Rules    []firewallRule    `json:"rules,omitempty"   jsonschema:"its rules once changed, in order"`
	Options  map[string]string `json:"options,omitempty" jsonschema:"its settings once changed"`
}

func registerFirewallTools(r *registry) {
	type firewallGetOut struct {
		Firewall string            `json:"firewall"          jsonschema:"which firewall: the cluster's, a node's, a guest's, a vnet's or a security group's"`
		Options  map[string]string `json:"options,omitempty" jsonschema:"its settings by PVE's names, as firewall_options_set takes them: enable says whether it is on, policy_in what it does with what no rule matches"`
		Rules    []firewallRule    `json:"rules"             jsonschema:"its rules in the order they are tried"`
		Aliases  []firewallAlias   `json:"aliases,omitempty" jsonschema:"for the cluster's and a guest's, its names for addresses"`
		IPSets   []firewallIPSet   `json:"ipsets,omitempty"  jsonschema:"for the cluster's and a guest's, its sets of addresses"`
		Groups   []firewallGroup   `json:"groups,omitempty"  jsonschema:"for the cluster's, its security groups"`
		Macros   []firewallMacro   `json:"macros,omitempty"  jsonschema:"on asking, the macros a rule can take, each a set of ports for one service"`
		Names    []firewallName    `json:"names,omitempty"   jsonschema:"on asking, the aliases and IP sets its rules can take as source or dest"`
	}
	type firewallGetIn struct {
		firewallAt
		Names bool `json:"names,omitempty" jsonschema:"also list the macros its rules can take, and the aliases and IP sets they can name"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "firewall_get",
		Description: "Describe one of PVE's firewalls: the cluster's, a node's, a guest's, a vnet's or a security group's. It says whether it is on and what it does with what no rule matches, its rules in order, and for the cluster and a guest their aliases and IP sets. On asking it lists what its rules can name.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in firewallGetIn) (*mcp.CallToolResult, firewallGetOut, error) {
		at, err := in.place(ctx, r)
		out := firewallGetOut{Firewall: at.name}
		if err != nil {
			return nil, out, err
		}
		if out.Rules, err = ruleRows(ctx, r, at); err != nil {
			return nil, out, err
		}
		if in.Names {
			if out.Macros, out.Names, err = namesOf(ctx, r, at); err != nil {
				return nil, out, err
			}
		}
		if at.kind == "group" {
			return nil, out, nil
		}

		if out.Options, err = entryAt(ctx, r, at.path+"/options"); err != nil {
			return nil, out, fmt.Errorf("reading %s's settings: %w", at.name, err)
		}
		delete(out.Options, "digest")
		if at.kind == "node" || at.kind == "vnet" {
			return nil, out, nil
		}
		if out.Aliases, err = aliasesAt(ctx, r, at); err != nil {
			return nil, out, err
		}
		if out.IPSets, err = ipsetsAt(ctx, r, at); err != nil {
			return nil, out, err
		}
		if at.kind == "cluster" {
			out.Groups, err = groupsOfFirewall(ctx, r)
		}

		return nil, out, err
	})

	type firewallOptionsSetIn struct {
		firewallAt
		Settings map[string]string `json:"settings,omitempty" jsonschema:"settings to set by PVE's names, as firewall_get gives them: {\"enable\": \"1\", \"policy_in\": \"DROP\"}"`
		Remove   []string          `json:"remove,omitempty"   jsonschema:"settings to take away, which puts PVE's default back"`
		DryRun   bool              `json:"dry_run,omitempty"  jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "firewall_options_set",
		Description: "Change a firewall's settings by PVE's names: turn it on or off, or say what it does with what no rule matches. A guest's firewall works only with the cluster's on and the guest's network card's firewall setting on. Each change is said with what it was.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in firewallOptionsSetIn) (*mcp.CallToolResult, firewallOut, error) {
		at, err := in.place(ctx, r)
		out := firewallOut{Changes: []string{}, DryRun: in.DryRun, Firewall: at.name}
		switch {
		case err != nil:
			return nil, out, err
		case at.kind == "group":
			return nil, out, errors.New("a security group has no settings of its own, only rules")
		}
		given, err := merged(in.Settings, nil)
		if err != nil {
			return nil, out, err
		}
		have, err := entryAt(ctx, r, at.path+"/options")
		if err != nil {
			return nil, out, fmt.Errorf("reading %s's settings: %w", at.name, err)
		}

		sent, err := out.changeEntry(ctx, r, at.name, at.path+"/options", have, given, in.Remove)
		if err != nil || !sent {
			return nil, out, err
		}
		out.Options, err = entryAt(ctx, r, at.path+"/options")
		delete(out.Options, "digest")

		return nil, out, err
	})

	registerFirewallRules(r)
	registerFirewallNames(r)
	registerFirewallGroups(r)
}

// firewallRuleIn is what a rule matches and does.
type firewallRuleIn struct {
	Type     string `json:"type"                jsonschema:"in, out, forward, or group to take up a security group's rules"`
	Action   string `json:"action"              jsonschema:"ACCEPT, DROP or REJECT; for type group, the security group's name"`
	Macro    string `json:"macro,omitempty"     jsonschema:"a ready-made set of protocols and ports by PVE's name, as SSH, HTTP, HTTPS, DNS or Ping, in place of proto and dport"`
	Source   string `json:"source,omitempty"    jsonschema:"where what it matches comes from: an address, a network, an alias, or +an IP set; anywhere unless given"`
	Dest     string `json:"dest,omitempty"      jsonschema:"where what it matches goes to, written as source is"`
	Proto    string `json:"proto,omitempty"     jsonschema:"the protocol, as tcp, udp or icmp"`
	Dport    string `json:"dport,omitempty"     jsonschema:"the ports it goes to, as 22, 80,443 or 8000:8100"`
	Sport    string `json:"sport,omitempty"     jsonschema:"the ports it comes from"`
	Iface    string `json:"iface,omitempty"     jsonschema:"on a guest's firewall, the network card it is for, as net0"`
	IcmpType string `json:"icmp_type,omitempty" jsonschema:"for icmp, the kind of message, as echo-request"`
	Log      string `json:"log,omitempty"       jsonschema:"how what it matches is logged: nolog, the default, or emerg, alert, crit, err, warning, notice, info or debug"`
	Enabled  *bool  `json:"enabled,omitempty"   jsonschema:"whether it is used; it is unless this is false"`
	Comment  string `json:"comment,omitempty"`
}

// settings are the rule by PVE's names, with an error for a kind or action PVE has none of.
func (in firewallRuleIn) settings() (map[string]string, error) {
	if !slices.Contains([]string{"in", "out", "forward", "group"}, in.Type) {
		return nil, fmt.Errorf("type %q is not in, out, forward or group", in.Type)
	}
	action := strings.TrimSpace(in.Action)
	if up := strings.ToUpper(action); slices.Contains([]string{"ACCEPT", "DROP", "REJECT"}, up) {
		action = up
	}
	if action == "" {
		return nil, errors.New("give action: ACCEPT, DROP or REJECT, or for type group the security group's name")
	}

	s := map[string]string{"type": in.Type, "action": action, "macro": in.Macro, "source": in.Source, "dest": in.Dest, "proto": in.Proto, "dport": in.Dport, "sport": in.Sport, "iface": in.Iface, "icmp-type": in.IcmpType, "log": in.Log, "comment": in.Comment, "enable": "1"}
	if in.Enabled != nil {
		s["enable"] = flagText(*in.Enabled)
	}
	maps.DeleteFunc(s, func(_, v string) bool { return v == "" })

	return s, nil
}

func registerFirewallRules(r *registry) {
	type firewallRuleAddIn struct {
		firewallAt
		firewallRuleIn
		Pos    *int64 `json:"pos,omitempty"     jsonschema:"where it goes, from 0 at the top, which is where it goes unless given"`
		DryRun bool   `json:"dry_run,omitempty" jsonschema:"say what would be added and add nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "firewall_rule_add",
		Description: "Add a rule to a firewall or security group, at the top unless placed: what traffic it matches, by direction, addresses, protocol and ports or a ready-made macro, and whether it is let through. A rule the same as one there already is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in firewallRuleAddIn) (*mcp.CallToolResult, firewallOut, error) {
		at, err := in.place(ctx, r)
		out := firewallOut{Changes: []string{}, DryRun: in.DryRun, Firewall: at.name}
		if err != nil {
			return nil, out, err
		}
		send, err := in.settings()
		if err != nil {
			return nil, out, err
		}
		rules, err := rulesAt(ctx, r, at)
		if err != nil {
			return nil, out, err
		}

		for _, have := range rules {
			if !slices.ContainsFunc(ruleMatch, func(k string) bool { return have[k] != send[k] }) {
				out.noted("nothing needed doing: rule %s of %s is that already", have["pos"], at.name)
				out.Rules, err = ruleRows(ctx, r, at)

				return nil, out, err
			}
		}
		rule := ruleOf(send)
		rule.Pos = 0
		if in.Pos != nil {
			rule.Pos = *in.Pos
			send["pos"] = strconv.FormatInt(*in.Pos, 10)
		}
		out.did("would add %s to %s", "added %s to %s", rule.said(), at.name)
		if in.DryRun {
			return nil, out, nil
		}

		if err := settingsCall(ctx, r.pve, http.MethodPost, at.rules, send, nil); err != nil {
			return nil, out, fmt.Errorf("adding a rule to %s: %w", at.name, err)
		}
		out.Rules, err = ruleRows(ctx, r, at)

		return nil, out, err
	})

	type firewallRuleUpdateIn struct {
		firewallAt
		Pos      int64             `json:"pos"                jsonschema:"the rule's place, as firewall_get gives it"`
		Settings map[string]string `json:"settings,omitempty" jsonschema:"settings to set by PVE's names: action, source, dest, proto, dport, sport, macro, iface, icmp-type, log, comment, and enable as 1 or 0"`
		Remove   []string          `json:"remove,omitempty"   jsonschema:"settings to take away, as source to match from anywhere"`
		MoveTo   *int64            `json:"move_to,omitempty"  jsonschema:"move it to this place, from 0 at the top"`
		DryRun   bool              `json:"dry_run,omitempty"  jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "firewall_rule_update",
		Description: "Change a firewall rule by its place, by PVE's names for its settings, turn it on or off, or move it up or down; rules are tried in order. It is refused if the rules changed since they were read. Each change is said with what it was.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in firewallRuleUpdateIn) (*mcp.CallToolResult, firewallOut, error) {
		at, err := in.place(ctx, r)
		out := firewallOut{Changes: []string{}, DryRun: in.DryRun, Firewall: at.name}
		if err != nil {
			return nil, out, err
		}
		given, err := merged(in.Settings, nil)
		if err != nil {
			return nil, out, err
		}
		if a, ok := given["action"]; ok && slices.Contains([]string{"ACCEPT", "DROP", "REJECT"}, strings.ToUpper(a)) {
			given["action"] = strings.ToUpper(a)
		}
		if len(given)+len(in.Remove) == 0 && in.MoveTo == nil {
			return nil, out, errors.New("give settings to set, remove to take away, or move_to")
		}
		path := at.rules + "/" + strconv.FormatInt(in.Pos, 10)
		have, err := ruleAt(ctx, r, at, in.Pos)
		if err != nil {
			return nil, out, err
		}
		if in.MoveTo != nil {
			rules, rerr := rulesAt(ctx, r, at)
			if rerr != nil {
				return nil, out, rerr
			}
			if *in.MoveTo < 0 || *in.MoveTo >= int64(len(rules)) {
				return nil, out, fmt.Errorf("%s has %d rules, so move_to is from 0 to %d", at.name, len(rules), len(rules)-1)
			}
		}

		if len(given)+len(in.Remove) > 0 {
			if _, err := out.changeEntry(ctx, r, fmt.Sprintf("rule %d of %s", in.Pos, at.name), path, have, given, in.Remove); err != nil {
				return nil, out, err
			}
		}
		if in.MoveTo != nil && *in.MoveTo != in.Pos {
			out.did("would move rule %d to %d", "moved rule %d to %d", in.Pos, *in.MoveTo)
			if strings.HasPrefix(out.Note, "nothing needed doing") {
				out.Note = ""
			}
			if !in.DryRun {
				if have, err = ruleAt(ctx, r, at, in.Pos); err != nil {
					return nil, out, err
				}
				// PVE puts the rule before the one at moveto, so one moved down is sent the place below where it ends
				moveto := *in.MoveTo
				if moveto > in.Pos {
					moveto++
				}
				send := map[string]string{"moveto": strconv.FormatInt(moveto, 10)}
				withDigest(send, have)
				if err := settingsCall(ctx, r.pve, http.MethodPut, path, send, nil); err != nil {
					return nil, out, fmt.Errorf("moving rule %d of %s: %w", in.Pos, at.name, err)
				}
			}
		}
		if !in.DryRun {
			out.Rules, err = ruleRows(ctx, r, at)
		}

		return nil, out, err
	})

	type firewallRuleDeleteIn struct {
		firewallAt
		Pos     int64 `json:"pos"               jsonschema:"the rule's place, as firewall_get gives it"`
		Confirm bool  `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type firewallRuleDeleteOut struct {
		removal
		Firewall string `json:"firewall"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "firewall_rule_delete",
		Description: "Remove a firewall rule by its place; the rules below it move up one. It is refused if the rules changed since they were read. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in firewallRuleDeleteIn) (*mcp.CallToolResult, firewallRuleDeleteOut, error) {
		at, err := in.place(ctx, r)
		out := firewallRuleDeleteOut{Firewall: at.name}
		if err != nil {
			return nil, out, err
		}
		have, err := ruleAt(ctx, r, at, in.Pos)
		if err != nil {
			return nil, out, err
		}

		out.goes("%s of %s", ruleOf(have).said(), at.name)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, at.rules+"/"+strconv.FormatInt(in.Pos, 10), url.Values{"digest": {have["digest"]}}); err != nil {
			return nil, out, fmt.Errorf("removing rule %d of %s: %w", in.Pos, at.name, err)
		}
		out.done()

		return nil, out, nil
	})
}

// ruleAt is the rule at a place in a firewall, with the digest a change to it sends back, or an error saying how many rules there are.
func ruleAt(ctx context.Context, r *registry, at firewallPlace, pos int64) (map[string]string, error) {
	rules, err := rulesAt(ctx, r, at)
	if err != nil {
		return nil, err
	}
	if pos < 0 || pos >= int64(len(rules)) {
		return nil, fmt.Errorf("%s has no rule %d: it has %d, from 0", at.name, pos, len(rules))
	}

	have, err := entryAt(ctx, r, at.rules+"/"+strconv.FormatInt(pos, 10))
	if err != nil {
		return nil, fmt.Errorf("reading rule %d of %s: %w", pos, at.name, err)
	}

	return have, nil
}

// namesPlace is the firewall named for an alias or IP set: the cluster's or a guest's, which alone have them.
func namesPlace(ctx context.Context, r *registry, at firewallAt) (firewallPlace, error) {
	if at.Node != "" || at.Vnet != "" || at.Group != "" {
		return firewallPlace{}, errors.New("only the cluster's firewall and a guest's have aliases and IP sets: name a guest, or nothing for the cluster's")
	}

	return at.place(ctx, r)
}

// cidrOf is an address or network as PVE takes it, or an error saying it is neither.
func cidrOf(s string) (string, error) {
	s = strings.TrimSpace(s)
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.String(), nil
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return a.String(), nil
	}

	return "", fmt.Errorf("%q is not an address or a network, as 192.0.2.10 or 192.0.2.0/24", s)
}

// usedBy are the rules of a firewall that name what is called name, as source or destination.
func usedBy(ctx context.Context, r *registry, at firewallPlace, name string) ([]string, error) {
	rules, err := ruleRows(ctx, r, at)
	out := []string{}
	for _, f := range rules {
		if slices.Contains(strings.Split(f.Source, ","), name) || slices.Contains(strings.Split(f.Dest, ","), name) {
			out = append(out, f.said())
		}
	}

	return out, err
}

func registerFirewallNames(r *registry) {
	type firewallAliasSetIn struct {
		firewallAt
		Name    string  `json:"name"              jsonschema:"its name, which rules take in place of the address"`
		CIDR    string  `json:"cidr"              jsonschema:"the address or network it names, as 192.0.2.10 or 192.0.2.0/24"`
		Comment *string `json:"comment,omitempty" jsonschema:"a note on it, kept as it is unless given; empty removes it"`
		DryRun  bool    `json:"dry_run,omitempty" jsonschema:"say what would change and change nothing"`
	}
	type firewallNamesOut struct {
		changed
		Firewall string          `json:"firewall"`
		Aliases  []firewallAlias `json:"aliases,omitempty" jsonschema:"its aliases once changed"`
		IPSets   []firewallIPSet `json:"ipsets,omitempty"  jsonschema:"its IP sets once changed"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "firewall_alias_set",
		Description: "Name an address or network on the cluster's firewall or a guest's, for rules to take by name; an alias of that name is changed to it. What is already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in firewallAliasSetIn) (*mcp.CallToolResult, firewallNamesOut, error) {
		at, err := namesPlace(ctx, r, in.firewallAt)
		out := firewallNamesOut{Changes: []string{}, DryRun: in.DryRun, Firewall: at.name}
		if err != nil {
			return nil, out, err
		}
		cidr, err := cidrOf(in.CIDR)
		if err != nil {
			return nil, out, err
		}
		have, err := entryIn(ctx, r, at.path+"/aliases", "name", in.Name)
		if err != nil {
			return nil, out, fmt.Errorf("reading %s's aliases: %w", at.name, err)
		}

		given := map[string]string{"cidr": cidr}
		if in.Comment != nil {
			given["comment"] = *in.Comment
		}
		if have == nil {
			out.did("would name %s %s on %s", "named %s %s on %s", cidr, in.Name, at.name)
			if !in.DryRun {
				given["name"] = in.Name
				maps.DeleteFunc(given, func(_, v string) bool { return v == "" })
				if err := settingsCall(ctx, r.pve, http.MethodPost, at.path+"/aliases", given, nil); err != nil {
					return nil, out, fmt.Errorf("naming %s on %s: %w", in.Name, at.name, err)
				}
			}
		} else {
			if in.Comment == nil {
				given["comment"] = have["comment"]
			}
			send, cerr := out.changesTo(have, given, nil)
			switch {
			case cerr != nil:
				return nil, out, cerr
			case len(send) == 0:
				out.noted("nothing needed doing: the alias %s is already as asked", in.Name)
			case !in.DryRun:
				// PVE takes an alias whole, and empties a comment not sent
				whole := map[string]string{"cidr": cidr, "comment": given["comment"]}
				withDigest(whole, have)
				if err := settingsCall(ctx, r.pve, http.MethodPut, at.path+"/aliases/"+url.PathEscape(in.Name), whole, nil); err != nil {
					return nil, out, fmt.Errorf("changing the alias %s: %w", in.Name, err)
				}
			}
		}
		if !in.DryRun {
			out.Aliases, err = aliasesAt(ctx, r, at)
		}

		return nil, out, err
	})

	type firewallAliasDeleteIn struct {
		firewallAt
		Name    string `json:"name"              jsonschema:"the alias's name, as firewall_get gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type firewallNameDeleteOut struct {
		removal
		Firewall string `json:"firewall"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "firewall_alias_delete",
		Description: "Remove an alias from the cluster's firewall or a guest's; PVE refuses while a rule takes it. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in firewallAliasDeleteIn) (*mcp.CallToolResult, firewallNameDeleteOut, error) {
		at, err := namesPlace(ctx, r, in.firewallAt)
		out := firewallNameDeleteOut{Firewall: at.name}
		if err != nil {
			return nil, out, err
		}
		have, err := entryIn(ctx, r, at.path+"/aliases", "name", in.Name)
		switch {
		case err != nil:
			return nil, out, fmt.Errorf("reading %s's aliases: %w", at.name, err)
		case have == nil:
			return nil, out, fmt.Errorf("%s has no alias %q: firewall_get lists them", at.name, in.Name)
		}
		users, err := usedBy(ctx, r, at, in.Name)
		if err != nil {
			return nil, out, err
		}
		if len(users) > 0 {
			return nil, out, fmt.Errorf("%s's %s takes the alias %s: change or remove it first", at.name, strings.Join(users, "; "), in.Name)
		}

		out.goes("the alias %s, for %s", in.Name, have["cidr"])
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, at.path+"/aliases/"+url.PathEscape(in.Name), url.Values{"digest": {have["digest"]}}); err != nil {
			return nil, out, fmt.Errorf("removing the alias %s: %w", in.Name, err)
		}
		out.done()

		return nil, out, nil
	})

	type firewallIPSetSetIn struct {
		firewallAt
		Name    string   `json:"name"              jsonschema:"its name, which a rule takes as +name; made when there is none"`
		Comment *string  `json:"comment,omitempty" jsonschema:"what it is for; empty takes it away"`
		Add     []string `json:"add,omitempty"     jsonschema:"addresses and networks to put in it, as 192.0.2.0/24; !192.0.2.5 takes one out of a wider entry"`
		Remove  []string `json:"remove,omitempty"  jsonschema:"entries to take out of it, as firewall_get gives them"`
		DryRun  bool     `json:"dry_run,omitempty" jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "firewall_ipset_set",
		Description: "Make or change an IP set on the cluster's firewall or a guest's: a set of addresses and networks rules take as +name, with entries added and taken out. What is already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in firewallIPSetSetIn) (*mcp.CallToolResult, firewallNamesOut, error) {
		at, err := namesPlace(ctx, r, in.firewallAt)
		out := firewallNamesOut{Changes: []string{}, DryRun: in.DryRun, Firewall: at.name}
		if err != nil {
			return nil, out, err
		}
		sets, err := entries(ctx, r, at.path+"/ipset", "name")
		if err != nil {
			return nil, out, fmt.Errorf("reading %s's IP sets: %w", at.name, err)
		}
		setPath := at.path + "/ipset/" + url.PathEscape(in.Name)

		have := map[string]map[string]string{}
		if set := sets[in.Name]; set == nil {
			out.did("would make the IP set %s on %s", "made the IP set %s on %s", in.Name, at.name)
			if !in.DryRun {
				send := map[string]string{"name": in.Name, "comment": strings.TrimSpace(ptrText(in.Comment))}
				maps.DeleteFunc(send, func(_, v string) bool { return v == "" })
				if err := settingsCall(ctx, r.pve, http.MethodPost, at.path+"/ipset", send, nil); err != nil {
					return nil, out, fmt.Errorf("making the IP set %s: %w", in.Name, err)
				}
			}
		} else {
			if in.Comment != nil && strings.TrimSpace(*in.Comment) != set["comment"] {
				out.did("would set its comment to %q", "set its comment to %q", strings.TrimSpace(*in.Comment))
				if !in.DryRun {
					send := map[string]string{"name": in.Name, "rename": in.Name, "comment": strings.TrimSpace(*in.Comment)}
					withDigest(send, set)
					if err := settingsCall(ctx, r.pve, http.MethodPost, at.path+"/ipset", send, nil); err != nil {
						return nil, out, fmt.Errorf("changing the IP set %s: %w", in.Name, err)
					}
				}
			}
			if have, err = entries(ctx, r, setPath, "cidr"); err != nil {
				return nil, out, fmt.Errorf("reading the IP set %s: %w", in.Name, err)
			}
		}

		for _, entry := range in.Add {
			cidr, cidrErr := cidrOf(strings.TrimPrefix(strings.TrimSpace(entry), "!"))
			if cidrErr != nil {
				return nil, out, cidrErr
			}
			except := strings.HasPrefix(strings.TrimSpace(entry), "!")
			if e, ok := have[cidr]; ok && (e["nomatch"] == "1") == except {
				continue
			}
			out.did("would put %s in %s", "put %s in %s", entry, in.Name)
			if !in.DryRun {
				if err := settingsCall(ctx, r.pve, http.MethodPost, setPath, map[string]string{"cidr": cidr, "nomatch": flagText(except)}, nil); err != nil {
					return nil, out, fmt.Errorf("putting %s in %s: %w", entry, in.Name, err)
				}
			}
		}
		for _, entry := range in.Remove {
			cidr, cidrErr := cidrOf(strings.TrimPrefix(strings.TrimSpace(entry), "!"))
			if cidrErr != nil {
				return nil, out, cidrErr
			}
			if _, ok := have[cidr]; !ok {
				continue
			}
			out.did("would take %s out of %s", "took %s out of %s", cidr, in.Name)
			if !in.DryRun {
				if err := deleteCall(ctx, r.pve, setPath+"/"+url.PathEscape(cidr), nil); err != nil {
					return nil, out, fmt.Errorf("taking %s out of %s: %w", cidr, in.Name, err)
				}
			}
		}
		if len(out.Changes) == 0 {
			out.noted("nothing needed doing: the IP set %s is already as asked", in.Name)
		}
		if !in.DryRun {
			out.IPSets, err = ipsetsAt(ctx, r, at)
		}

		return nil, out, err
	})

	type firewallIPSetDeleteIn struct {
		firewallAt
		Name    string `json:"name"              jsonschema:"the IP set's name, as firewall_get gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it and its entries: without this the answer says what would go and removes nothing"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "firewall_ipset_delete",
		Description: "Remove an IP set and its entries from the cluster's firewall or a guest's; it is refused while a rule takes it. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in firewallIPSetDeleteIn) (*mcp.CallToolResult, firewallNameDeleteOut, error) {
		at, err := namesPlace(ctx, r, in.firewallAt)
		out := firewallNameDeleteOut{Firewall: at.name}
		if err != nil {
			return nil, out, err
		}
		sets, err := ipsetsAt(ctx, r, at)
		if err != nil {
			return nil, out, err
		}
		i := slices.IndexFunc(sets, func(s firewallIPSet) bool { return s.Name == in.Name })
		if i < 0 {
			return nil, out, fmt.Errorf("%s has no IP set %q: firewall_get lists them", at.name, in.Name)
		}
		users, err := usedBy(ctx, r, at, "+"+in.Name)
		if err != nil {
			return nil, out, err
		}
		if len(users) > 0 {
			return nil, out, fmt.Errorf("%s's %s takes the IP set %s: change or remove it first", at.name, strings.Join(users, "; "), in.Name)
		}

		out.goes("the IP set %s", in.Name)
		for _, e := range sets[i].Entries {
			out.goes("its entry %s", map[bool]string{true: "!", false: ""}[e.Except]+e.CIDR)
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, at.path+"/ipset/"+url.PathEscape(in.Name), url.Values{"force": {"1"}}); err != nil {
			return nil, out, fmt.Errorf("removing the IP set %s: %w", in.Name, err)
		}
		out.done()

		return nil, out, nil
	})
}

// ptrText is the text behind p, or "" when there is none.
func ptrText(p *string) string {
	if p == nil {
		return ""
	}

	return *p
}

func registerFirewallGroups(r *registry) {
	type firewallGroupCreateIn struct {
		Group   string `json:"group"             jsonschema:"its name: letters, digits, dashes and underscores, starting with a letter"`
		Comment string `json:"comment,omitempty"`
		DryRun  bool   `json:"dry_run,omitempty" jsonschema:"say what would be made and make nothing"`
	}
	type firewallGroupOut struct {
		changed
		Groups []firewallGroup `json:"groups,omitempty" jsonschema:"the security groups once made"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "firewall_group_create",
		Description: "Make a security group on the cluster's firewall: rules kept together, which firewall_rule_add fills with group and a rule of type group takes up on any firewall. A group of that name already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in firewallGroupCreateIn) (*mcp.CallToolResult, firewallGroupOut, error) {
		out := firewallGroupOut{Changes: []string{}, DryRun: in.DryRun}
		all, err := entries(ctx, r, "/cluster/firewall/groups", "group")
		if err != nil {
			return nil, out, fmt.Errorf("listing the security groups: %w", err)
		}
		if all[in.Group] != nil {
			out.noted("nothing needed doing: there is a security group %s already", in.Group)
			out.Groups, err = groupsOfFirewall(ctx, r)

			return nil, out, err
		}

		out.did("would make the security group %s", "made the security group %s", in.Group)
		if in.DryRun {
			return nil, out, nil
		}
		send := map[string]string{"group": in.Group, "comment": in.Comment}
		maps.DeleteFunc(send, func(_, v string) bool { return v == "" })
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/firewall/groups", send, nil); err != nil {
			return nil, out, fmt.Errorf("making the security group %s: %w", in.Group, err)
		}
		out.Groups, err = groupsOfFirewall(ctx, r)

		return nil, out, err
	})

	type firewallGroupDeleteIn struct {
		Group   string `json:"group"             jsonschema:"the security group's name, as firewall_get gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type firewallGroupDeleteOut struct {
		removal
		Group string `json:"group"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "firewall_group_delete",
		Description: "Remove an empty security group from the cluster's firewall; one holding rules is refused, as firewall_rule_delete removes them, and PVE refuses while a rule takes it up. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in firewallGroupDeleteIn) (*mcp.CallToolResult, firewallGroupDeleteOut, error) {
		out := firewallGroupDeleteOut{Group: in.Group}
		at, err := firewallAt{Group: in.Group}.place(ctx, r)
		if err != nil {
			return nil, out, err
		}
		rules, err := rulesAt(ctx, r, at)
		if err != nil {
			return nil, out, err
		}
		if len(rules) > 0 {
			return nil, out, fmt.Errorf("the security group %s holds %d rules, and only an empty one is removed: firewall_rule_delete with group removes them", in.Group, len(rules))
		}

		out.goes("the security group %s", in.Group)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, at.path, nil); err != nil {
			return nil, out, fmt.Errorf("removing the security group %s: %w", in.Group, err)
		}
		out.done()

		return nil, out, nil
	})

	type firewallLogIn struct {
		Node  string `json:"node,omitempty"  jsonschema:"a node's firewall log, by name"`
		Guest string `json:"guest,omitempty" jsonschema:"a guest's firewall log, by name or id"`
		Since string `json:"since,omitempty" jsonschema:"only lines after this long ago, as 30m or 2h; the last hour unless given"`
		Tail  int    `json:"tail,omitempty"  jsonschema:"only the last this many lines, 50 unless given, 1000 at most"`
	}
	type firewallLogOut struct {
		Firewall string   `json:"firewall"`
		Lines    []string `json:"lines"    jsonschema:"what it logged, oldest first: what it let through or stopped, as its rules say to log"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "firewall_log",
		Description: "Show what a node's or guest's firewall logged: the traffic it let through or stopped, for rules and settings that log. Only lines of the last hour unless since says otherwise.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in firewallLogIn) (*mcp.CallToolResult, firewallLogOut, error) {
		var out firewallLogOut
		if in.Node == "" && in.Guest == "" {
			return nil, out, errors.New("name a node or a guest: the cluster has no log of its own")
		}
		at, err := firewallAt{Node: in.Node, Guest: in.Guest}.place(ctx, r)
		out.Firewall = at.name
		if err != nil {
			return nil, out, err
		}
		since := time.Hour
		if in.Since != "" {
			if since, err = time.ParseDuration(in.Since); err != nil || since <= 0 {
				return nil, out, fmt.Errorf("since %q is not a time ago, as 30m or 2h", in.Since)
			}
		}

		var lines []struct {
			T string `json:"t"`
		}
		query := url.Values{"since": {strconv.FormatInt(time.Now().Add(-since).Unix(), 10)}, "limit": {"100000"}}
		if err := readCall(ctx, r.pve, at.path+"/log?"+query.Encode(), &lines); err != nil {
			return nil, out, fmt.Errorf("reading %s's log: %w", at.name, err)
		}
		tail := min(cmp.Or(in.Tail, 50), 1000)
		out.Lines = []string{}
		for _, l := range lines[max(0, len(lines)-tail):] {
			if l.T != "no content" {
				out.Lines = append(out.Lines, l.T)
			}
		}

		return nil, out, nil
	})
}

package tools

import (
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// firewallCluster is the canned cluster's firewalls: the cluster's with a rule letting SSH in from the IP set admins and one taking up the security
// group web, its alias gw, and web's own, which is on and empty.
func firewallCluster(t *testing.T) *pvetest.Server {
	t.Helper()

	p := cluster(t)
	p.Answer("GET /cluster/firewall/rules", `[{"pos":0,"type":"in","action":"ACCEPT","macro":"SSH","source":"+admins","enable":1,"digest":"f1"},{"pos":1,"type":"group","action":"web","enable":1,"digest":"f1"}]`)
	p.Answer("GET /cluster/firewall/rules/0", `{"pos":0,"type":"in","action":"ACCEPT","macro":"SSH","source":"+admins","enable":1,"digest":"f1"}`)
	p.Answer("GET /cluster/firewall/rules/1", `{"pos":1,"type":"group","action":"web","enable":1,"digest":"f1"}`)
	p.Answer("GET /cluster/firewall/options", `{"enable":0,"policy_in":"DROP","digest":"o1"}`)
	p.Answer("GET /cluster/firewall/aliases", `[{"name":"gw","cidr":"192.0.2.1","comment":"the way out","digest":"a1"}]`)
	p.Answer("GET /cluster/firewall/aliases/gw", `{"name":"gw","cidr":"192.0.2.1","comment":"the way out","digest":"a1"}`)
	p.Answer("GET /cluster/firewall/ipset", `[{"name":"admins","comment":"desks","digest":"i1"}]`)
	p.Answer("GET /cluster/firewall/ipset/admins", `[{"cidr":"192.0.2.0/28","nomatch":0},{"cidr":"192.0.2.5","nomatch":1,"comment":"the printer"}]`)
	p.Answer("GET /cluster/firewall/groups", `[{"group":"web","digest":"g1"},{"group":"empty","comment":"unused"}]`)
	p.Answer("GET /cluster/firewall/groups/web", `[{"pos":0,"type":"in","action":"ACCEPT","macro":"HTTPS","enable":1}]`)
	p.Answer("GET /cluster/firewall/groups/empty", `[]`)
	p.Answer("GET /nodes/pve1/qemu/100/firewall/rules", `[]`)
	p.Answer("GET /nodes/pve1/qemu/100/firewall/options", `{"enable":1,"dhcp":1,"digest":"w1"}`)
	p.Answer("GET /nodes/pve1/qemu/100/firewall/aliases", `[]`)
	p.Answer("GET /nodes/pve1/qemu/100/firewall/ipset", `[]`)

	return p
}

// A firewall is described with its settings, its rules in order, its aliases and IP sets with their entries, and the cluster's security groups.
func TestFirewallsAreDescribed(t *testing.T) {
	t.Parallel()

	p := firewallCluster(t)
	p.Answer("GET /nodes/pve1/firewall/log", `[{"n":1,"t":"0 5 - 25/Dec/2026:12:00:01 +0000 policy DROP: IN=vmbr0 SRC=192.0.2.99"},{"n":2,"t":"0 5 - 25/Dec/2026:12:00:02 +0000 policy DROP: IN=vmbr0 SRC=192.0.2.98"}]`)
	s := session(t, p, Options{})

	got := s.Call(t, "firewall_get", nil)
	rules := acctest.Rows(t, got["rules"], "rules")
	sets := acctest.Rows(t, got["ipsets"], "ipsets")
	groups := acctest.Rows(t, got["groups"], "groups")
	if got["firewall"] != "the cluster's firewall" || acctest.Object(t, got["options"], "options")["policy_in"] != "DROP" || len(rules) != 2 || rules[0]["macro"] != "SSH" || !acctest.BoolOf(rules[0]["enabled"]) {
		t.Fatalf("firewall_get = %v", got)
	}
	if entries := acctest.Rows(t, sets[0]["entries"], "entries"); len(entries) != 2 || !acctest.BoolOf(entries[1]["except"]) || entries[1]["comment"] != "the printer" {
		t.Errorf("the IP set admins = %v", sets[0])
	}
	if len(groups) != 2 || groups[0]["group"] != "empty" || acctest.Num(t, groups[1]["rules"], "rules") != 1 {
		t.Errorf("groups = %v", groups)
	}

	if group := s.Call(t, "firewall_get", map[string]any{"group": "web"}); len(acctest.Rows(t, group["rules"], "rules")) != 1 || group["options"] != nil {
		t.Errorf("the group web = %v", group)
	}
	if guest := s.Call(t, "firewall_get", map[string]any{"guest": "web"}); guest["firewall"] != "100 (web)'s firewall" || acctest.Object(t, guest["options"], "options")["enable"] != "1" || guest["groups"] != nil {
		t.Errorf("web's firewall = %v", guest)
	}
	if msg := s.CallErr(t, "firewall_get", map[string]any{"node": "pve1", "guest": "web"}); !strings.Contains(msg, "name one of node, guest, vnet and group") {
		t.Errorf("two firewalls named = %q", msg)
	}

	// on asking, a guest's firewall lists the macros and the names its rules can take, its own beside the cluster's
	p.Answer("GET /cluster/firewall/macros", `[{"macro":"SSH","descr":"Secure shell traffic"},{"macro":"HTTP","descr":"Hypertext Transfer Protocol (WWW)"}]`)
	p.Answer("GET /nodes/pve1/qemu/100/firewall/refs", `[{"ref":"dc/admins","name":"admins","type":"ipset","scope":"dc"},{"ref":"guest/office","name":"office","type":"alias","scope":"guest","comment":"made up"}]`)
	named := s.Call(t, "firewall_get", map[string]any{"guest": "web", "names": true})
	if macros, names := acctest.Rows(t, named["macros"], "macros"), acctest.Rows(t, named["names"], "names"); len(macros) != 2 || macros[0]["macro"] != "HTTP" || len(names) != 2 || names[1]["name"] != "guest/office" || names[1]["scope"] != "guest" {
		t.Errorf("what web's rules can name = %v", named)
	}
	if vnet := s.Call(t, "firewall_get", nil); vnet["macros"] != nil {
		t.Errorf("names not asked for = %v", vnet["macros"])
	}

	logged := s.Call(t, "firewall_log", map[string]any{"node": "pve1", "tail": 1})
	if lines := acctest.Strs(t, logged["lines"], "lines"); len(lines) != 1 || !strings.Contains(lines[0], "192.0.2.98") || p.Last("GET /nodes/pve1/firewall/log").Query.Get("since") == "" {
		t.Errorf("firewall_log = %v", logged)
	}
	if msg := s.CallErr(t, "firewall_log", nil); !strings.Contains(msg, "name a node or a guest") {
		t.Errorf("the cluster's log = %q", msg)
	}
}

// A rule is added once, at the top unless placed, changed by what differs with the digest its firewall was read with, moved, and removed by place.
func TestFirewallRulesAreAddedChangedMovedAndRemoved(t *testing.T) {
	t.Parallel()

	p := firewallCluster(t)
	for _, call := range []string{"POST /cluster/firewall/rules", "PUT /cluster/firewall/rules/0", "DELETE /cluster/firewall/rules/1", "PUT /cluster/firewall/options", "POST /cluster/firewall/groups/web"} {
		p.Answer(call, `null`)
	}
	s := session(t, p, everything)

	added := s.Call(t, "firewall_rule_add", map[string]any{"type": "in", "action": "accept", "proto": "tcp", "dport": "443", "source": "192.0.2.0/24", "comment": "web"})
	if sent := sentAs(p.Last("POST /cluster/firewall/rules"), "type", "action", "proto", "dport", "source", "enable", "pos"); sent["action"] != `"ACCEPT"` || sent["enable"] != `"1"` || sent["dport"] != `"443"` || sent["pos"] != "" {
		t.Errorf("firewall_rule_add sent %v", sent)
	}
	if changes := acctest.Strs(t, added["changes"], "changes"); len(changes) != 1 || changes[0] != "added rule 0, in ACCEPT tcp port 443 from 192.0.2.0/24 to the cluster's firewall" {
		t.Errorf("firewall_rule_add changes = %v", changes)
	}
	if again := s.Call(t, "firewall_rule_add", map[string]any{"type": "in", "action": "ACCEPT", "macro": "SSH", "source": "+admins"}); !strings.Contains(acctest.Str(again["note"]), "rule 0 of the cluster's firewall is that already") {
		t.Errorf("a rule there already = %v", again)
	}
	s.Call(t, "firewall_rule_add", map[string]any{"group": "web", "type": "in", "action": "ACCEPT", "macro": "HTTP", "pos": 1})
	if p.Last("POST /cluster/firewall/groups/web").Sent("pos") != `"1"` {
		t.Errorf("a rule added to a group sent %s", p.Last("POST /cluster/firewall/groups/web").Body)
	}
	if msg := s.CallErr(t, "firewall_rule_add", map[string]any{"type": "sideways", "action": "ACCEPT"}); !strings.Contains(msg, "not in, out, forward or group") {
		t.Errorf("a type there is none of = %q", msg)
	}

	changed := s.Call(t, "firewall_rule_update", map[string]any{"pos": 0, "settings": map[string]any{"source": "+admins", "log": "info"}})
	if sent := sentAs(p.Last("PUT /cluster/firewall/rules/0"), "source", "log", "digest"); sent["source"] != "" || sent["log"] != `"info"` || sent["digest"] != `"f1"` || len(acctest.Strs(t, changed["changes"], "changes")) != 1 {
		t.Errorf("firewall_rule_update sent %v", sent)
	}
	if msg := s.CallErr(t, "firewall_rule_update", map[string]any{"pos": 0, "move_to": 2}); !strings.Contains(msg, "has 2 rules, so move_to is from 0 to 1") {
		t.Errorf("moving a rule past the last = %q", msg)
	}

	// PVE puts a rule before the one at moveto, so to end at 1 from 0 it is sent 2
	moved := s.Call(t, "firewall_rule_update", map[string]any{"pos": 0, "move_to": 1})
	if sent := sentAs(p.Last("PUT /cluster/firewall/rules/0"), "moveto", "digest"); sent["moveto"] != `"2"` || sent["digest"] != `"f1"` || moved["note"] != nil {
		t.Errorf("moving a rule sent %v, answered %v", sent, moved)
	}
	if msg := s.CallErr(t, "firewall_rule_update", map[string]any{"pos": 5, "settings": map[string]any{"log": "info"}}); !strings.Contains(msg, "has no rule 5: it has 2") {
		t.Errorf("a rule there is none of = %q", msg)
	}

	if asked := s.Call(t, "firewall_rule_delete", map[string]any{"pos": 1}); !slices.Equal(acctest.Strs(t, asked["would_go"], "would_go"), []string{"rule 1, group web of the cluster's firewall"}) {
		t.Errorf("without confirm = %v", asked)
	}
	s.Call(t, "firewall_rule_delete", map[string]any{"pos": 1, "confirm": true})
	if p.Last("DELETE /cluster/firewall/rules/1").Query.Get("digest") != "f1" {
		t.Errorf("firewall_rule_delete sent %v", p.Last("DELETE /cluster/firewall/rules/1").Query)
	}

	s.Call(t, "firewall_options_set", map[string]any{"settings": map[string]any{"enable": "1", "policy_in": "DROP"}})
	if sent := sentAs(p.Last("PUT /cluster/firewall/options"), "enable", "policy_in", "digest"); sent["enable"] != `"1"` || sent["policy_in"] != "" || sent["digest"] != `"o1"` {
		t.Errorf("firewall_options_set sent %v", sent)
	}
	if msg := s.CallErr(t, "firewall_options_set", map[string]any{"group": "web", "settings": map[string]any{"enable": "1"}}); !strings.Contains(msg, "no settings of its own") {
		t.Errorf("a group's settings = %q", msg)
	}
}

// Aliases and IP sets are made and changed by what differs, and removed only when no rule takes them; security groups only when empty.
func TestFirewallNamesAndGroupsAreSetAndRemoved(t *testing.T) {
	t.Parallel()

	p := firewallCluster(t)
	for _, call := range []string{"POST /cluster/firewall/aliases", "PUT /cluster/firewall/aliases/gw", "DELETE /cluster/firewall/aliases/gw", "POST /cluster/firewall/ipset", "POST /cluster/firewall/ipset/admins", "POST /cluster/firewall/ipset/hosts", "DELETE /cluster/firewall/ipset/admins/192.0.2.0/28", "POST /cluster/firewall/groups", "DELETE /cluster/firewall/groups/empty"} {
		p.Answer(call, `null`)
	}
	p.Answer("GET /cluster/firewall/ipset/hosts", `[]`)
	s := session(t, p, everything)

	s.Call(t, "firewall_alias_set", map[string]any{"name": "dns", "cidr": "192.0.2.53"})
	if sent := sentAs(p.Last("POST /cluster/firewall/aliases"), "name", "cidr"); sent["name"] != `"dns"` || sent["cidr"] != `"192.0.2.53"` {
		t.Errorf("a new alias sent %v", sent)
	}
	s.Call(t, "firewall_alias_set", map[string]any{"name": "gw", "cidr": "192.0.2.254"})
	if sent := sentAs(p.Last("PUT /cluster/firewall/aliases/gw"), "cidr", "comment", "digest"); sent["cidr"] != `"192.0.2.254"` || sent["comment"] != `"the way out"` || sent["digest"] != `"a1"` {
		t.Errorf("changing an alias sent %v, want its comment kept", sent)
	}
	s.Call(t, "firewall_alias_set", map[string]any{"name": "gw", "cidr": "192.0.2.1", "comment": ""})
	if sent := sentAs(p.Last("PUT /cluster/firewall/aliases/gw"), "cidr", "comment"); sent["cidr"] != `"192.0.2.1"` || sent["comment"] != `""` {
		t.Errorf("emptying an alias's comment sent %v", sent)
	}
	if msg := s.CallErr(t, "firewall_alias_set", map[string]any{"node": "pve1", "name": "x", "cidr": "192.0.2.1"}); !strings.Contains(msg, "only the cluster's firewall and a guest's") {
		t.Errorf("an alias on a node = %q", msg)
	}
	if msg := s.CallErr(t, "firewall_alias_set", map[string]any{"name": "x", "cidr": "gateway"}); !strings.Contains(msg, "not an address or a network") {
		t.Errorf("an alias of no address = %q", msg)
	}
	if got := s.Call(t, "firewall_alias_delete", map[string]any{"name": "gw", "confirm": true}); !acctest.BoolOf(got["removed"]) || p.Last("DELETE /cluster/firewall/aliases/gw").Query.Get("digest") != "a1" {
		t.Errorf("firewall_alias_delete = %v", got)
	}

	changed := s.Call(t, "firewall_ipset_set", map[string]any{"name": "admins", "add": []any{"192.0.2.16/28", "!192.0.2.5"}, "remove": []any{"192.0.2.0/28"}})
	if changes := acctest.Strs(t, changed["changes"], "changes"); !slices.Equal(changes, []string{"put 192.0.2.16/28 in admins", "took 192.0.2.0/28 out of admins"}) {
		t.Errorf("firewall_ipset_set changes = %v", changes)
	}
	if sent := sentAs(p.Last("POST /cluster/firewall/ipset/admins"), "cidr", "nomatch"); sent["cidr"] != `"192.0.2.16/28"` || sent["nomatch"] != `"0"` {
		t.Errorf("an entry put in sent %v", sent)
	}
	s.Call(t, "firewall_ipset_set", map[string]any{"name": "hosts", "comment": "the hosts", "add": []any{"192.0.2.10"}})
	if p.Last("POST /cluster/firewall/ipset").Sent("comment") != `"the hosts"` || p.Last("POST /cluster/firewall/ipset/hosts").Sent("cidr") != `"192.0.2.10"` {
		t.Errorf("a new IP set sent %s", p.Last("POST /cluster/firewall/ipset").Body)
	}
	if msg := s.CallErr(t, "firewall_ipset_delete", map[string]any{"name": "admins", "confirm": true}); !strings.Contains(msg, "takes the IP set admins") {
		t.Errorf("removing an IP set a rule takes = %q", msg)
	}

	s.Call(t, "firewall_group_create", map[string]any{"group": "db", "comment": "databases"})
	if p.Last("POST /cluster/firewall/groups").Sent("group") != `"db"` {
		t.Errorf("firewall_group_create sent %s", p.Last("POST /cluster/firewall/groups").Body)
	}
	if msg := s.CallErr(t, "firewall_group_delete", map[string]any{"group": "web", "confirm": true}); !strings.Contains(msg, "holds 1 rules") {
		t.Errorf("removing a group with rules = %q", msg)
	}
	if got := s.Call(t, "firewall_group_delete", map[string]any{"group": "empty", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("firewall_group_delete = %v", got)
	}
}

// The firewalls' parts are refused what cannot be, left alone when already as asked, and only described on a dry run or without confirm. A guest's
// alias a rule takes is not removed, and a guest's IP set is removed with its entries.
func TestFirewallPartsAreRefusedLeftAloneOrOnlyDescribed(t *testing.T) {
	t.Parallel()

	p := firewallCluster(t)
	p.Answer("GET /nodes/pve1/firewall/rules", `[]`)
	p.Answer("GET /nodes/pve1/firewall/options", `{"enable":1,"digest":"n1"}`)
	p.Answer("GET /nodes/pve1/firewall/log", `[{"n":1,"t":"no content"}]`)
	p.Answer("GET /nodes/pve1/qemu/100/firewall/rules", `[{"pos":0,"type":"in","action":"ACCEPT","source":"dns","enable":1,"digest":"r1"}]`)
	p.Answer("GET /nodes/pve1/qemu/100/firewall/aliases", `[{"name":"dns","cidr":"192.0.2.53","digest":"a2"},{"name":"old","cidr":"192.0.2.9","digest":"a2"}]`)
	p.Answer("GET /nodes/pve1/qemu/100/firewall/aliases/dns", `{"name":"dns","cidr":"192.0.2.53","digest":"a2"}`)
	p.Answer("GET /nodes/pve1/qemu/100/firewall/aliases/old", `{"name":"old","cidr":"192.0.2.9","digest":"a2"}`)
	p.Answer("GET /nodes/pve1/qemu/100/firewall/ipset", `[{"name":"lan","digest":"i2"}]`)
	p.Answer("GET /nodes/pve1/qemu/100/firewall/ipset/lan", `[{"cidr":"192.0.2.0/24","nomatch":0},{"cidr":"192.0.2.7","nomatch":1}]`)
	p.Answer("DELETE /nodes/pve1/qemu/100/firewall/ipset/lan", `null`)
	p.Answer("POST /cluster/firewall/ipset", `null`)
	s := session(t, p, everything)

	if node := s.Call(t, "firewall_get", map[string]any{"node": "pve1"}); node["firewall"] != "pve1's firewall" || node["aliases"] != nil || acctest.Object(t, node["options"], "options")["enable"] != "1" {
		t.Errorf("pve1's firewall = %v", node)
	}
	if logged := s.Call(t, "firewall_log", map[string]any{"node": "pve1", "since": "2h"}); len(acctest.Strs(t, logged["lines"], "lines")) != 0 {
		t.Errorf("a log with nothing in it = %v", logged)
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"firewall_get", map[string]any{"group": "nogroup"}, `there is no security group "nogroup"`},
		{"firewall_log", map[string]any{"node": "pve1", "since": "yesterday"}, `since "yesterday" is not a time ago`},
		{"firewall_rule_add", map[string]any{"type": "in", "action": " "}, "give action: ACCEPT, DROP or REJECT"},
		{"firewall_rule_update", map[string]any{"pos": 0}, "give settings to set, remove to take away, or move_to"},
		{"firewall_alias_delete", map[string]any{"guest": "web", "name": "nope"}, `has no alias "nope"`},
		{"firewall_alias_delete", map[string]any{"guest": "web", "name": "dns"}, "takes the alias dns: change or remove it first"},
		{"firewall_ipset_set", map[string]any{"name": "admins", "add": []any{"nonsense"}}, "nonsense"},
		{"firewall_ipset_set", map[string]any{"name": "admins", "remove": []any{"nonsense"}}, "nonsense"},
		{"firewall_ipset_delete", map[string]any{"name": "nope"}, `has no IP set "nope"`},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"firewall_alias_set", map[string]any{"name": "gw", "cidr": "192.0.2.1"}, "nothing needed doing: the alias gw is already as asked"},
		{"firewall_alias_delete", map[string]any{"guest": "web", "name": "old"}, "nothing was removed: confirm removes it"},
		{"firewall_ipset_set", map[string]any{"name": "admins", "remove": []any{"192.0.2.99"}}, "nothing needed doing: the IP set admins is already as asked"},
		{"firewall_group_create", map[string]any{"group": "web"}, "nothing needed doing: there is a security group web already"},
		{"firewall_group_delete", map[string]any{"group": "empty"}, "nothing was removed: confirm removes it"},
	} {
		if got := s.Call(t, c.tool, c.args); !strings.Contains(acctest.Str(got["note"]), c.says) {
			t.Errorf("%s %v = %v, want %q", c.tool, c.args, got, c.says)
		}
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		said string
	}{
		{"firewall_rule_add", map[string]any{"type": "out", "action": "drop", "proto": "udp", "enabled": false, "dry_run": true}, "would add rule 0, out DROP udp switched off"},
		{"firewall_rule_update", map[string]any{"pos": 0, "settings": map[string]any{"action": "drop"}, "dry_run": true}, "set action from ACCEPT to DROP"},
		{"firewall_rule_update", map[string]any{"pos": 0, "settings": map[string]any{"macro": "SSH"}, "move_to": 1, "dry_run": true}, "would move rule 0 to 1"},
		{"firewall_group_create", map[string]any{"group": "db2", "dry_run": true}, "db2"},
	} {
		got := s.Call(t, c.tool, c.args)
		if said := strings.Join(acctest.Strs(t, got["changes"], "changes"), " "); !strings.Contains(said, c.said) || strings.Contains(acctest.Str(got["note"]), "nothing needed doing") {
			t.Errorf("%s's dry run = %v, want %q in what it says", c.tool, got, c.said)
		}
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}

	if got := s.Call(t, "firewall_ipset_set", map[string]any{"name": "admins", "comment": "the desks"}); !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{`set its comment to "the desks"`}) || p.Last("POST /cluster/firewall/ipset").Sent("rename") != `"admins"` {
		t.Errorf("changing an IP set's comment = %v, sent %s", got, p.Last("POST /cluster/firewall/ipset").Body)
	}

	asked := s.Call(t, "firewall_ipset_delete", map[string]any{"guest": "web", "name": "lan"})
	if wouldGo := acctest.Strs(t, asked["would_go"], "would_go"); !slices.Equal(wouldGo, []string{"the IP set lan", "its entry 192.0.2.0/24", "its entry !192.0.2.7"}) || acctest.Str(asked["note"]) != "nothing was removed: confirm removes it" {
		t.Errorf("without confirm = %v", asked)
	}
	if got := s.Call(t, "firewall_ipset_delete", map[string]any{"guest": "web", "name": "lan", "confirm": true}); !acctest.BoolOf(got["removed"]) || p.Last("DELETE /nodes/pve1/qemu/100/firewall/ipset/lan").Query.Get("force") != "1" {
		t.Errorf("firewall_ipset_delete = %v", got)
	}
}

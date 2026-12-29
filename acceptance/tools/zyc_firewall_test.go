//go:build acceptance

package tools_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// posOf is the place of the rule the cluster's firewall holds with that comment, or -1 when it holds none.
func posOf(t *testing.T, comment string) int {
	t.Helper()

	rules := acctest.Rows(t, suite.Call(t, "firewall_get", nil)["rules"], "rules")
	if i := slices.IndexFunc(rules, func(r map[string]any) bool { return r["comment"] == comment }); i >= 0 {
		return acctest.Num(t, rules[i]["pos"], "pos")
	}

	return -1
}

// The cluster's firewall, left off so nothing is cut off, is given an alias, an IP set, a security group and rules taking them, which are changed,
// moved and removed with all of it; a node's and a guest's settings are changed and put back, and a node's log is read.
//
//nolint:paralleltest // the tests share one PVE
func TestTheFirewallIsSetUpAndTakenDown(t *testing.T) {
	const alias, set, group, ssh, web = "lab-gw", "lab-admins", "lab-web", "ssh from the lab's admins", "the lab's web group"
	removeLater(t, "firewall_alias_delete", map[string]any{"name": alias, "confirm": true}, "has no alias")
	removeLater(t, "firewall_ipset_delete", map[string]any{"name": set, "confirm": true}, "has no IP set")
	removeLater(t, "firewall_group_delete", map[string]any{"group": group, "confirm": true}, "there is no security group")

	// a cluster whose firewall was never set up has no settings, and is off
	if cluster, ok := suite.Call(t, "firewall_get", nil)["options"].(map[string]any); ok && cluster["enable"] == "1" {
		t.Fatalf("the cluster's firewall is on, and this test leaves it off: %v", cluster)
	}

	suite.Call(t, "firewall_alias_set", map[string]any{"name": alias, "cidr": "192.0.2.1", "comment": "the lab's gateway"})
	if out := suite.Call(t, "firewall_alias_set", map[string]any{"name": alias, "cidr": "192.0.2.254"}); len(acctest.Strs(t, out["changes"], "changes")) != 1 {
		t.Errorf("changing the alias = %v", out)
	}
	sets := suite.Call(t, "firewall_ipset_set", map[string]any{"name": set, "comment": "the lab's desks", "add": []any{"192.0.2.0/28", "!192.0.2.5"}})
	if got := acctest.Rows(t, sets["ipsets"], "ipsets"); len(got) != 1 || len(acctest.Rows(t, got[0]["entries"], "entries")) != 2 {
		t.Errorf("firewall_ipset_set = %v", sets)
	}
	// a rule takes PVE's macros and the cluster's aliases and IP sets by name
	named := suite.Call(t, "firewall_get", map[string]any{"names": true})
	if macros := acctest.Rows(t, named["macros"], "macros"); !slices.ContainsFunc(macros, func(m map[string]any) bool { return m["macro"] == "SSH" }) {
		t.Errorf("the firewall's macros = %v", macros)
	}
	names := acctest.Rows(t, named["names"], "names")
	held := make([]string, 0, len(names))
	for _, n := range names {
		held = append(held, acctest.Str(n["type"])+" "+acctest.Str(n["name"]))
	}
	for kind, name := range map[string]string{"alias": alias, "ipset": set} {
		if !slices.ContainsFunc(held, func(h string) bool { return strings.HasPrefix(h, kind) && strings.HasSuffix(h, name) }) {
			t.Errorf("the names a rule takes = %v, want the %s %s", held, kind, name)
		}
	}
	suite.Call(t, "firewall_group_create", map[string]any{"group": group, "comment": "made by the live tests"})
	suite.Call(t, "firewall_rule_add", map[string]any{"group": group, "type": "in", "action": "ACCEPT", "macro": "HTTPS"})

	sshRule := map[string]any{"type": "in", "action": "accept", "macro": "SSH", "source": "+" + set, "comment": ssh}
	suite.Call(t, "firewall_rule_add", sshRule)
	if again := suite.Call(t, "firewall_rule_add", sshRule); !strings.Contains(acctest.Str(again["note"]), "is that already") {
		t.Errorf("adding it again = %v", again)
	}
	suite.Call(t, "firewall_rule_add", map[string]any{"type": "group", "action": group, "comment": web})
	defer func() {
		for _, comment := range []string{web, ssh} {
			if pos := posOf(t, comment); pos >= 0 {
				suite.Undo(t, "firewall_rule_delete", map[string]any{"pos": pos, "confirm": true})
			}
		}
	}()

	// PVE puts a rule added at the top, so the group's rule is above the ssh rule; it goes up one and back down
	pos := posOf(t, ssh)
	if pos < 1 {
		t.Fatalf("the ssh rule is at %d, want it below the group's", pos)
	}
	suite.Call(t, "firewall_rule_update", map[string]any{"pos": pos, "settings": map[string]any{"log": "info"}, "move_to": pos - 1})
	if moved := posOf(t, ssh); moved != pos-1 {
		t.Errorf("the rule is at %d after moving it from %d up one", moved, pos)
	}
	suite.Call(t, "firewall_rule_update", map[string]any{"pos": pos - 1, "move_to": pos})
	if moved := posOf(t, ssh); moved != pos {
		t.Errorf("the rule is at %d after moving it from %d down one", moved, pos-1)
	}
	if _, err := suite.Invoke("firewall_ipset_delete", map[string]any{"name": set, "confirm": true}); err == nil || !strings.Contains(err.Error(), "takes the IP set") {
		t.Errorf("removing an IP set a rule takes = %v", err)
	}

	for _, at := range []map[string]any{{"node": layout.Node}, {"guest": layout.WebName}} {
		name := map[bool]string{true: "log_level_in", false: "policy_in"}[at["node"] != nil]
		suite.PutBack(t, "firewall_options_set", with(at, "remove", []any{name}))
		value := map[bool]string{true: "info", false: "DROP"}[at["node"] != nil]
		if out := suite.Call(t, "firewall_options_set", with(at, "settings", map[string]any{name: value})); acctest.Object(t, out["options"], "options")[name] != value {
			t.Errorf("firewall_options_set on %v = %v", at, out)
		}
	}
	if logged := suite.Call(t, "firewall_log", map[string]any{"node": layout.Node, "since": "10m"}); logged["lines"] == nil {
		t.Errorf("firewall_log = %v", logged)
	}

	for _, comment := range []string{web, ssh} {
		if gone := suite.Call(t, "firewall_rule_delete", map[string]any{"pos": posOf(t, comment), "confirm": true}); !acctest.BoolOf(gone["removed"]) {
			t.Errorf("removing %q = %v", comment, gone)
		}
	}
	if gone := suite.Call(t, "firewall_rule_delete", map[string]any{"group": group, "pos": 0, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("removing the group's rule = %v", gone)
	}
	for tool, args := range map[string]map[string]any{"firewall_group_delete": {"group": group}, "firewall_ipset_delete": {"name": set}, "firewall_alias_delete": {"name": alias}} {
		if gone := suite.Call(t, tool, with(args, "confirm", true)); !acctest.BoolOf(gone["removed"]) {
			t.Errorf("%s = %v", tool, gone)
		}
	}
}

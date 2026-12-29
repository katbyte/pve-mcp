//go:build acceptance

package tools_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// removeLater calls a tool once the test ends to remove what it made, unless the test did: an error saying any of gone is that.
func removeLater(t *testing.T, tool string, args map[string]any, gone ...string) {
	t.Helper()

	t.Cleanup(func() {
		_, err := suite.Invoke(tool, args)
		if err == nil || slices.ContainsFunc(gone, func(g string) bool { return strings.Contains(err.Error(), g) }) {
			return
		}
		t.Errorf("removing with %s %v: %v", tool, args, err)
	})
}

// Settings the cluster shares are set, read back, set again to no change, and put back as they were.
//
//nolint:paralleltest // the tests share one PVE
func TestTheClustersSettingsAreChanged(t *testing.T) {
	before := acctest.Object(t, suite.Call(t, "cluster_options_get", nil)["options"], "options")
	if before["email_from"] != nil || before["max_workers"] != nil {
		t.Fatalf("the cluster has email_from or max_workers set already, which this test sets: %v", before)
	}
	suite.PutBack(t, "cluster_options_set", map[string]any{"remove": []any{"email_from", "max_workers"}})

	set := map[string]any{"settings": map[string]any{"email_from": "pve@example.net", "max_workers": "2"}}
	got := suite.Call(t, "cluster_options_set", set)
	if options := acctest.Object(t, got["options"], "options"); options["email_from"] != "pve@example.net" || options["max_workers"] != "2" || len(acctest.Strs(t, got["changes"], "changes")) != 2 {
		t.Errorf("cluster_options_set = %v", got)
	}
	if again := suite.Call(t, "cluster_options_set", set); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") {
		t.Errorf("setting it again = %v", again)
	}

	back := suite.Call(t, "cluster_options_set", map[string]any{"remove": []any{"email_from", "max_workers"}})
	if options := acctest.Object(t, back["options"], "options"); options["email_from"] != nil || options["max_workers"] != nil {
		t.Errorf("taking them away = %v", back)
	}
}

// High availability is told to leave db alone, which arms nothing on the nodes, has how it looks after it changed, a rule made, changed and
// removed for it, is disarmed and armed again, and lets it go.
//
//nolint:paralleltest // the tests share one PVE
func TestHighAvailabilityIsSetUpAndTakenDown(t *testing.T) {
	const rule = "db-on-pve1"
	removeLater(t, "ha_resource_remove", map[string]any{"guest": layout.DBName, "confirm": true}, "does not look after")
	removeLater(t, "ha_rule_delete", map[string]any{"rule": rule, "confirm": true}, "there is no rule")
	suite.PutBack(t, "ha_arm", nil)

	if status := suite.Call(t, "ha_status", nil); !acctest.BoolOf(status["quorate"]) {
		t.Fatalf("ha_status = %v, want the cluster quorate", status)
	}

	// ignored, so no node takes up the guard that restarts it when the cluster is lost, which a later test does
	added := suite.Call(t, "ha_resource_add", map[string]any{"guest": layout.DBName, "state": "ignored"})
	if guest := acctest.Object(t, added["guest"], "guest"); guest["sid"] != "ct:101" || guest["wanted"] != "ignored" {
		t.Fatalf("ha_resource_add = %v", added)
	}
	changed := suite.Call(t, "ha_resource_update", map[string]any{"guest": layout.DBName, "max_restart": 2, "comment": "by the live tests"})
	if guest := acctest.Object(t, changed["guest"], "guest"); acctest.Num(t, guest["max_restart"], "max_restart") != 2 || guest["comment"] != "by the live tests" {
		t.Errorf("ha_resource_update = %v", changed)
	}

	made := suite.Call(t, "ha_rule_create", map[string]any{"rule": rule, "type": "node-affinity", "guests": []any{layout.DBName}, "nodes": []any{layout.Node + ":2"}})
	if got := acctest.Object(t, made["rule"], "rule"); !slices.Equal(acctest.Strs(t, got["nodes"], "nodes"), []string{layout.Node + ":2"}) || acctest.BoolOf(got["strict"]) {
		t.Errorf("ha_rule_create = %v", made)
	}
	suite.Call(t, "ha_rule_update", map[string]any{"rule": rule, "strict": true})
	rules := acctest.Rows(t, suite.Call(t, "ha_rule_list", nil)["rules"], "rules")
	if len(rules) != 1 || !acctest.BoolOf(rules[0]["strict"]) {
		t.Errorf("ha_rule_list = %v", rules)
	}
	if guests := acctest.Rows(t, suite.Call(t, "ha_resource_list", nil)["guests"], "guests"); len(guests) != 1 || !slices.Equal(acctest.Strs(t, guests[0]["rules"], "rules"), []string{rule}) {
		t.Errorf("ha_resource_list = %v", guests)
	}
	if gone := suite.Call(t, "ha_rule_delete", map[string]any{"rule": rule, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("ha_rule_delete = %v", gone)
	}

	if off := suite.Call(t, "ha_disarm", nil); len(acctest.Strs(t, off["changes"], "changes")) != 1 && !strings.Contains(acctest.Str(off["note"]), "nothing needed doing") {
		t.Errorf("ha_disarm = %v", off)
	}
	suite.Call(t, "ha_arm", nil)

	if gone := suite.Call(t, "ha_resource_remove", map[string]any{"guest": layout.DBName, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("ha_resource_remove = %v", gone)
	}
}

// A simple zone, a vnet in it and a subnet of it are made, applied to both nodes, changed, removed and applied again, and the list says what waits
// after each.
//
//nolint:paralleltest // the tests share one PVE
func TestTheNetworkIsMadeAppliedAndRemoved(t *testing.T) {
	const zone, vnet, subnet = "lab", "labnet", "10.99.0.0/24"
	suite.PutBack(t, "sdn_apply", map[string]any{"wait": 300})
	removeLater(t, "sdn_zone_delete", map[string]any{"zone": zone, "confirm": true}, "there is no zone")
	removeLater(t, "sdn_vnet_delete", map[string]any{"vnet": vnet, "confirm": true}, "there is no vnet")
	removeLater(t, "sdn_subnet_delete", map[string]any{"vnet": vnet, "subnet": subnet, "confirm": true}, "there is no vnet", "has no subnet")

	waiting := func() []string { return acctest.Strs(t, suite.Call(t, "sdn_list", nil)["waiting"], "waiting") }
	if w := waiting(); len(w) != 0 {
		t.Fatalf("changes wait already: %v", w)
	}

	suite.Call(t, "sdn_zone_create", map[string]any{"zone": zone, "type": "simple", "mtu": 1450})
	suite.Call(t, "sdn_vnet_create", map[string]any{"vnet": vnet, "zone": zone, "alias": "the live tests"})
	suite.Call(t, "sdn_subnet_create", map[string]any{"vnet": vnet, "subnet": subnet, "gateway": "10.99.0.1", "snat": false})
	if w := waiting(); !slices.Equal(w, []string{"the zone lab (new)", "the vnet labnet (new)", "the subnet 10.99.0.0/24 of labnet (new)"}) {
		t.Errorf("waiting = %v", w)
	}

	applied := suite.Call(t, "sdn_apply", map[string]any{"wait": 300})
	if task := acctest.Object(t, applied["task"], "task"); !acctest.BoolOf(task["ok"]) {
		t.Fatalf("sdn_apply = %v", applied)
	}
	up := acctest.EventuallyWithin(time.Minute, func() bool {
		zones := acctest.Rows(t, suite.Call(t, "sdn_list", nil)["zones"], "zones")

		return len(zones) == 1 && len(acctest.Rows(t, zones[0]["status"], "status")) == 2
	})
	if !up || len(waiting()) != 0 {
		t.Errorf("the zone is not on both nodes once applied: %v", suite.Call(t, "sdn_list", nil))
	}

	if got := suite.Call(t, "sdn_subnet_update", map[string]any{"vnet": vnet, "subnet": subnet, "settings": map[string]any{"gateway": "10.99.0.254"}}); !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"set gateway from 10.99.0.1 to 10.99.0.254"}) {
		t.Errorf("sdn_subnet_update = %v", got)
	}
	suite.Call(t, "sdn_vnet_update", map[string]any{"vnet": vnet, "settings": map[string]any{"alias": "changed by the live tests"}})
	suite.Call(t, "sdn_zone_update", map[string]any{"zone": zone, "settings": map[string]any{"mtu": "1400"}})
	if w := waiting(); len(w) != 3 {
		t.Errorf("waiting after the changes = %v", w)
	}

	for _, step := range []struct {
		tool string
		args map[string]any
	}{
		{"sdn_subnet_delete", map[string]any{"vnet": vnet, "subnet": subnet, "confirm": true}},
		{"sdn_vnet_delete", map[string]any{"vnet": vnet, "confirm": true}},
		{"sdn_zone_delete", map[string]any{"zone": zone, "confirm": true}},
	} {
		if got := suite.Call(t, step.tool, step.args); !acctest.BoolOf(got["removed"]) {
			t.Errorf("%s = %v", step.tool, got)
		}
	}
	if got := suite.Call(t, "sdn_apply", map[string]any{"wait": 300}); !acctest.BoolOf(acctest.Object(t, got["task"], "task")["ok"]) {
		t.Errorf("applying the removal = %v", got)
	}
	if w := waiting(); len(w) != 0 {
		t.Errorf("changes still wait after the removal was applied: %v", w)
	}
}

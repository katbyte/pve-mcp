//go:build acceptance

package tools_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// The MAC address pve2 is woken by, made up: QEMU wakes no machine, so it only has to be one.
const pve2MAC = "02:00:00:00:00:12"

// A bridge is made on pve1 and applied, changed and applied, then removed and applied; a change taken back never reaches the node.
//
//nolint:paralleltest // the tests share one PVE
func TestANodesNetworkIsChangedAndApplied(t *testing.T) {
	const bridge = "vmbr9"
	removeLater(t, "node_network_delete", map[string]any{"node": layout.Node, "iface": bridge, "confirm": true}, "has no")
	t.Cleanup(func() { _, _ = suite.Invoke("node_network_apply", map[string]any{"node": layout.Node, "wait": 120}) })

	made := suite.Call(t, "node_network_set", map[string]any{"node": layout.Node, "iface": bridge, "type": "bridge", "settings": map[string]any{"cidr": "198.51.100.1/24", "autostart": "1", "comments": "made by the live tests"}})
	if len(acctest.Strs(t, made["changes"], "changes")) == 0 {
		t.Fatalf("node_network_set = %v", made)
	}
	listed := suite.Call(t, "node_network_list", map[string]any{"node": layout.Node, "type": "bridge"})
	if pending := acctest.Strs(t, listed["pending"], "pending"); !slices.ContainsFunc(pending, func(l string) bool { return strings.Contains(l, bridge) }) {
		t.Errorf("the changes waiting = %v", pending)
	}
	if applied := suite.Call(t, "node_network_apply", map[string]any{"node": layout.Node, "wait": 120}); !acctest.BoolOf(acctest.Object(t, applied["task"], "task")["ok"]) {
		t.Fatalf("node_network_apply = %v", applied)
	}
	up := acctest.Rows(t, suite.Call(t, "node_network_list", map[string]any{"node": layout.Node, "type": "bridge"})["interfaces"], "interfaces")
	if i := slices.IndexFunc(up, func(n map[string]any) bool { return n["iface"] == bridge }); i < 0 || !acctest.BoolOf(up[i]["active"]) || up[i]["cidr"] != "198.51.100.1/24" {
		t.Errorf("the bridges once applied = %v", up)
	}

	suite.Call(t, "node_network_set", map[string]any{"node": layout.Node, "iface": bridge, "settings": map[string]any{"comments": "changed and taken back"}})
	if back := suite.Call(t, "node_network_apply", map[string]any{"node": layout.Node, "revert": true}); len(acctest.Strs(t, back["changes"], "changes")) == 0 {
		t.Errorf("taking the change back = %v", back)
	}
	suite.Call(t, "node_network_set", map[string]any{"node": layout.Node, "iface": bridge, "settings": map[string]any{"cidr": "198.51.100.2/24"}})
	suite.Call(t, "node_network_apply", map[string]any{"node": layout.Node, "wait": 120})

	if gone := suite.Call(t, "node_network_delete", map[string]any{"node": layout.Node, "iface": bridge, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("node_network_delete = %v", gone)
	}
	suite.Call(t, "node_network_apply", map[string]any{"node": layout.Node, "wait": 120})
	if left := acctest.Rows(t, suite.Call(t, "node_network_list", map[string]any{"node": layout.Node})["interfaces"], "interfaces"); slices.ContainsFunc(left, func(n map[string]any) bool { return n["iface"] == bridge }) {
		t.Errorf("%s is still there: %v", bridge, left)
	}
}

// A hosts line is added to pve1 and taken out, pve2 is given a description and the MAC address it is woken by, the time zone is changed and put
// back, and cron is stopped and started; pve2 goes into maintenance and back.
//
//nolint:paralleltest // the tests share one PVE
func TestANodesSettingsAndServicesAreChanged(t *testing.T) {
	before := suite.Call(t, "node_settings_get", map[string]any{"node": layout.Node})
	zone := acctest.Str(before["timezone"])

	suite.PutBack(t, "node_settings_set", map[string]any{"node": layout.Node, "hosts_remove": []any{"192.0.2.50"}})
	suite.Call(t, "node_settings_set", map[string]any{"node": layout.Node, "hosts": map[string]any{"192.0.2.50": "nas.example.net nas"}})
	if hosts := acctest.Rows(t, suite.Call(t, "node_settings_get", map[string]any{"node": layout.Node})["hosts"], "hosts"); !slices.ContainsFunc(hosts, func(l map[string]any) bool { return l["address"] == "192.0.2.50" }) {
		t.Errorf("the hosts file = %v", hosts)
	}
	if out := suite.Call(t, "node_settings_set", map[string]any{"node": layout.Node, "hosts_remove": []any{"nas"}}); len(acctest.Strs(t, out["changes"], "changes")) != 1 {
		t.Errorf("taking the line out = %v", out)
	}

	suite.PutBack(t, "node_settings_set", map[string]any{"node": layout.Node, "timezone": zone})
	if out := suite.Call(t, "node_settings_set", map[string]any{"node": layout.Node, "timezone": "Europe/Berlin"}); acctest.Object(t, out["settings"], "settings")["timezone"] != "Europe/Berlin" {
		t.Errorf("setting the time zone = %v", out)
	}

	// pve2 keeps the MAC address: it is woken by it once it is switched off, as zzd_node_test.go does
	suite.Call(t, "node_settings_set", map[string]any{"node": layout.Second, "settings": map[string]any{"description": "the live tests' second node", "wakeonlan": pve2MAC}})
	if got := suite.Call(t, "node_settings_get", map[string]any{"node": layout.Second}); acctest.Object(t, got["settings"], "settings")["wakeonlan"] != pve2MAC {
		t.Errorf("pve2's settings = %v", got)
	}

	services := acctest.Rows(t, suite.Call(t, "node_service_list", map[string]any{"node": layout.Node})["services"], "services")
	if !slices.ContainsFunc(services, func(s map[string]any) bool { return s["service"] == "cron" && acctest.BoolOf(s["running"]) }) {
		t.Fatalf("pve1's services = %v", services)
	}
	suite.PutBack(t, "node_service_control", map[string]any{"node": layout.Node, "service": "cron", "action": "start", "wait": 60})
	if out := suite.Call(t, "node_service_control", map[string]any{"node": layout.Node, "service": "cron", "action": "stop", "wait": 60}); acctest.BoolOf(acctest.Object(t, out["service"], "service")["running"]) {
		t.Errorf("stopping cron = %v", out)
	}
	if out := suite.Call(t, "node_service_control", map[string]any{"node": layout.Node, "service": "cron", "action": "start", "wait": 60}); !acctest.BoolOf(acctest.Object(t, out["service"], "service")["running"]) {
		t.Errorf("starting cron = %v", out)
	}
	if msg := suite.CallErr(t, "node_service_control", map[string]any{"node": layout.Node, "service": "pveproxy", "action": "stop"}); msg == "" {
		t.Error("stopping pveproxy was not refused")
	}

	// with no guest under high availability its manager may not take the request up, so only that each is taken is checked
	suite.PutBack(t, "node_maintenance", map[string]any{"node": layout.Second, "maintenance": false})
	suite.Call(t, "node_maintenance", map[string]any{"node": layout.Second, "maintenance": true})
	suite.Call(t, "node_maintenance", map[string]any{"node": layout.Second, "maintenance": false})
}

// pve1's repositories are switched from the enterprise ones, which need a subscription, to no-subscription, its updates read, and put back.
//
//nolint:paralleltest // the tests share one PVE
func TestANodesUpdatesAreFound(t *testing.T) {
	listed := suite.Call(t, "node_repository_list", map[string]any{"node": layout.Node})
	enable, disable := []any{}, []any{}
	for _, s := range acctest.Rows(t, listed["standard"], "standard") {
		handle := acctest.Str(s["handle"])
		switch {
		case handle == "no-subscription" && s["state"] != "enabled":
			enable = append(enable, handle)
		case strings.Contains(handle, "enterprise") && s["state"] == "enabled":
			disable = append(disable, handle)
		}
	}
	if len(enable)+len(disable) > 0 {
		suite.PutBack(t, "node_repository_set", map[string]any{"node": layout.Node, "enable": disable, "disable": enable})
		if out := suite.Call(t, "node_repository_set", map[string]any{"node": layout.Node, "enable": enable, "disable": disable}); len(acctest.Strs(t, out["changes"], "changes")) != len(enable)+len(disable) {
			t.Errorf("node_repository_set = %v", out)
		}
	}

	refreshed := suite.Call(t, "node_updates_refresh", map[string]any{"node": layout.Node, "wait": 600})
	if !acctest.BoolOf(acctest.Object(t, refreshed["task"], "task")["ok"]) {
		t.Fatalf("node_updates_refresh = %v", refreshed)
	}
	updates := suite.Call(t, "node_updates", map[string]any{"node": layout.Node})
	if !strings.HasPrefix(acctest.Str(updates["pve_manager"]), "9.") || acctest.Object(t, updates["proxmox"], "proxmox")["proxmox-ve"] == nil || len(acctest.Rows(t, updates["updates"], "updates")) != acctest.Num(t, refreshed["updates"], "updates") {
		t.Errorf("node_updates = %v, after %v", updates, refreshed)
	}
	if acctest.Num(t, refreshed["updates"], "updates") > 0 {
		if logs := acctest.Rows(t, suite.Call(t, "node_updates", map[string]any{"node": layout.Node, "changelogs": true})["changelogs"], "changelogs"); len(logs) == 0 || acctest.Str(logs[0]["source"]) == "" {
			t.Errorf("the updates' changelogs = %v", logs)
		}
	}

	// a node set up from its installer has run apt for nothing yet, so its history may be empty; a run not in it is refused
	history := suite.Call(t, "node_update_history", map[string]any{"node": layout.Node})
	if runs := acctest.Rows(t, history["runs"], "runs"); len(runs) > 0 && runs[0]["started"] == nil {
		t.Errorf("node_update_history = %v", history)
	}
	if msg := suite.CallErr(t, "node_update_history", map[string]any{"node": layout.Node, "run": "2001-01-01T00:00:00Z"}); !strings.Contains(msg, "no run begun at") {
		t.Errorf("a run not there = %q", msg)
	}

	// a key is only tried as a dry run, which sends nothing to Proxmox; the node has none to take away
	key := secretFile(t, "pve2c-0123456789")
	if dry := suite.Call(t, "node_subscription_set", map[string]any{"node": layout.Node, "key_file": key, "dry_run": true}); len(acctest.Strs(t, dry["changes"], "changes")) != 1 {
		t.Errorf("node_subscription_set as a dry run = %v", dry)
	}
	if none := suite.Call(t, "node_subscription_delete", map[string]any{"node": layout.Node, "confirm": true}); !strings.Contains(acctest.Str(none["note"]), "has no subscription key") {
		t.Errorf("node_subscription_delete with no key = %v", none)
	}
}

// pve1's system log, access log, hardware, processors and history are read.
//
//nolint:paralleltest // the tests share one PVE
func TestANodesLogsHardwareAndHistoryAreRead(t *testing.T) {
	if lines := acctest.Strs(t, suite.Call(t, "node_journal", map[string]any{"node": layout.Node, "since": "2h", "tail": 20})["lines"], "lines"); len(lines) == 0 || len(lines) > 20 {
		t.Errorf("node_journal = %v", lines)
	}
	calls := acctest.Rows(t, suite.Call(t, "node_access_log", map[string]any{"node": layout.Node, "since": "1h", "method": "get", "tail": 10})["entries"], "entries")
	if len(calls) == 0 || slices.ContainsFunc(calls, func(c map[string]any) bool { return c["method"] != "GET" }) {
		t.Errorf("node_access_log = %v", calls)
	}

	hardware := suite.Call(t, "node_hardware", map[string]any{"node": layout.Node})
	if len(acctest.Rows(t, hardware["pci"], "pci")) == 0 {
		t.Errorf("node_hardware = %v", hardware)
	}
	capable := suite.Call(t, "node_capabilities", map[string]any{"node": layout.Node})
	if len(acctest.Rows(t, capable["cpu_models"], "cpu_models")) == 0 || len(acctest.Strs(t, capable["machines"], "machines")) == 0 {
		t.Errorf("node_capabilities = %v", capable)
	}

	for tool, args := range map[string]map[string]any{
		"node_history":    {"node": layout.Node, "timeframe": "hour"},
		"guest_history":   {"guest": layout.WebName, "timeframe": "day"},
		"storage_history": {"storage": layout.BackupStorage, "node": layout.Node},
	} {
		if got := suite.Call(t, tool, args); len(acctest.Object(t, got["summary"], "summary")) == 0 {
			t.Errorf("%s = %v", tool, got)
		}
	}
}

// A folder is mapped for the cluster, checked on pve1, described and removed; a CPU model is made, changed and removed.
//
//nolint:paralleltest // the tests share one PVE
func TestMappingsAndCPUModelsAreMadeAndRemoved(t *testing.T) {
	const share, model = "lab-share", "lab-cpu"
	removeLater(t, "mapping_delete", map[string]any{"kind": "dir", "id": share, "confirm": true}, "there is no")
	removeLater(t, "cpu_model_delete", map[string]any{"name": model, "confirm": true}, "there is no")

	made := suite.Call(t, "mapping_create", map[string]any{"kind": "dir", "id": share, "map": []any{"node=" + layout.Node + ",path=/var/lib/vz"}})
	if m := acctest.Object(t, made["mapping"], "mapping"); m["id"] != share {
		t.Fatalf("mapping_create = %v", made)
	}
	if out := suite.Call(t, "mapping_update", map[string]any{"kind": "dir", "id": share, "description": "made by the live tests"}); acctest.Object(t, out["mapping"], "mapping")["description"] != "made by the live tests" {
		t.Errorf("mapping_update = %v", out)
	}
	checked := acctest.Rows(t, suite.Call(t, "mapping_list", map[string]any{"kind": "dir", "check": layout.Node})["mappings"], "mappings")
	if i := slices.IndexFunc(checked, func(m map[string]any) bool { return m["id"] == share }); i < 0 || checked[i]["problems"] != nil {
		t.Errorf("mapping_list checked on pve1 = %v", checked)
	}
	if gone := suite.Call(t, "mapping_delete", map[string]any{"kind": "dir", "id": share, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("mapping_delete = %v", gone)
	}

	if out := suite.Call(t, "cpu_model_create", map[string]any{"name": model, "reported_model": "kvm64", "flags": []any{"+aes"}}); acctest.Object(t, out["model"], "model")["name"] != model {
		t.Fatalf("cpu_model_create = %v", out)
	}
	if out := suite.Call(t, "cpu_model_update", map[string]any{"name": model, "flags": []any{"+aes", "-pcid"}}); !slices.Equal(acctest.Strs(t, acctest.Object(t, out["model"], "model")["flags"], "flags"), []string{"+aes", "-pcid"}) {
		t.Errorf("cpu_model_update = %v", out)
	}
	if models := acctest.Rows(t, suite.Call(t, "cpu_model_list", nil)["models"], "models"); len(models) != 1 {
		t.Errorf("cpu_model_list = %v", models)
	}
	if gone := suite.Call(t, "cpu_model_delete", map[string]any{"name": model, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("cpu_model_delete = %v", gone)
	}
}

// The cluster's log is read, a schedule checked, and what the suite's own token may do said.
//
//nolint:paralleltest // the tests share one PVE
func TestTheClusterLogASchedulesRunsAndPermissionsAreRead(t *testing.T) {
	if log := acctest.Rows(t, suite.Call(t, "cluster_log", map[string]any{"most": 20})["entries"], "entries"); len(log) == 0 {
		t.Error("the cluster's log is empty")
	}
	if next := acctest.Strs(t, suite.Call(t, "schedule_check", map[string]any{"schedule": layout.PoolSchedule, "times": 3})["next"], "next"); len(next) != 3 {
		t.Errorf("schedule_check = %v", next)
	}
	if msg := suite.CallErr(t, "schedule_check", map[string]any{"schedule": "every so often"}); msg == "" {
		t.Error("a schedule PVE does not read was taken")
	}
	grants := acctest.Rows(t, suite.Call(t, "user_permissions", nil)["grants"], "grants")
	if !slices.ContainsFunc(grants, func(g map[string]any) bool {
		return g["path"] == "/" && slices.Contains(acctest.Strs(t, g["privileges"], "privileges"), "Sys.Audit")
	}) {
		t.Errorf("user_permissions = %v", grants)
	}
}

//go:build acceptance

package tools_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// A copy of the template is made, changed, put in a pool, named by a backup job and taken out, and removed with the pool and the job; each answer
// says how things are after it. What the test makes is removed when it ends, however far it got, so the audits after it find nothing of it.
//
//nolint:paralleltest // the tests share one PVE
func TestAGuestIsCopiedChangedPooledAndRemoved(t *testing.T) {
	const name, vmid, pool, job = "scratch", 950, "scratch", "scratch-job"
	suite.DeleteLaterIfThere(t, "pool_delete", map[string]any{"pool": pool, "confirm": true}, "there is no pool")
	suite.DeleteLaterIfThere(t, "backup_job_delete", map[string]any{"id": job, "confirm": true}, "there is no backup job")
	suite.DeleteLaterIfThere(t, "guest_delete", map[string]any{"guest": strconv.Itoa(vmid), "purge": true, "confirm": true, "wait": 300}, "no guest in the cluster has")

	held := acctest.Rows(t, suite.Call(t, "template_list", map[string]any{"name": layout.DBTemplate, "downloaded": true})["templates"], "templates")
	if len(held) == 0 || !strings.HasPrefix(strings.Join(acctest.Strs(t, held[0]["downloaded"], "downloaded"), " "), layout.TemplateFolder+":vztmpl/"+layout.DBTemplate) {
		t.Errorf("the templates held = %v, want the one db was made from", held)
	}

	copied := suite.Call(t, "guest_clone", map[string]any{"guest": layout.Template, "name": name, "vmid": vmid, "node": layout.Node, "wait": 300})
	if guest := acctest.Object(t, copied["guest"], "guest"); acctest.Num(t, guest["vmid"], "vmid") != vmid || guest["status"] != "stopped" || !acctest.BoolOf(acctest.Object(t, copied["task"], "task")["ok"]) {
		t.Fatalf("guest_clone = %v", copied)
	}

	set := suite.Call(t, "guest_config_set", map[string]any{"guest": name, "settings": map[string]any{"memory": "96"}, "remove": []any{"description"}})
	config := acctest.Object(t, set["config"], "config")
	if _, kept := config["description"]; kept || config["memory"] != "96" || !slices.Contains(acctest.Strs(t, set["changes"], "changes"), "set memory from 64 to 96") {
		t.Errorf("guest_config_set = %v", set)
	}
	if again := suite.Call(t, "guest_config_set", map[string]any{"guest": name, "settings": map[string]any{"memory": "96"}}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") {
		t.Errorf("settings already as asked = %v", again)
	}

	// a cloud-init drive is added and its user set; the machine is stopped, so its drive is made at start and nothing waits
	suite.Call(t, "guest_config_set", map[string]any{"guest": name, "settings": map[string]any{"ide2": layout.DBRootStorage + ":cloudinit", "ciuser": "lab"}})
	ci := suite.Call(t, "guest_cloudinit_get", map[string]any{"guest": name, "show": "user"})
	if rows := rowsBy(t, ci["settings"], "setting"); rows["ciuser"]["value"] != "lab" || !strings.Contains(acctest.Str(ci["file"]), "user: lab") {
		t.Errorf("guest_cloudinit_get = %v", ci)
	}
	if got := suite.Call(t, "guest_cloudinit_update", map[string]any{"guest": name}); !strings.Contains(acctest.Str(got["note"]), "nothing needed doing") {
		t.Errorf("guest_cloudinit_update = %v", got)
	}

	made := suite.Call(t, "pool_create", map[string]any{"pool": pool, "comment": "made by the live tests", "guests": []any{name}})
	if guests := acctest.Rows(t, acctest.Object(t, made["pool"], "pool")["guests"], "guests"); len(guests) != 1 || acctest.Num(t, guests[0]["vmid"], "vmid") != vmid {
		t.Errorf("pool_create = %v", made)
	}
	pools := acctest.Rows(t, suite.Call(t, "pool_list", nil)["pools"], "pools")
	if !slices.ContainsFunc(pools, func(p map[string]any) bool { return p["pool"] == pool }) || !slices.ContainsFunc(pools, func(p map[string]any) bool { return p["pool"] == layout.Pool }) {
		t.Errorf("pool_list = %v, want %s and %s", pools, layout.Pool, pool)
	}
	suite.Call(t, "pool_set", map[string]any{"pool": pool, "comment": "", "remove_guests": []any{name}})
	if got := suite.Call(t, "pool_get", map[string]any{"pool": pool}); len(acctest.Rows(t, got["guests"], "guests")) != 0 || got["comment"] != nil {
		t.Errorf("pool_get after pool_set = %v, want it empty", got)
	}

	suite.Call(t, "backup_job_create", map[string]any{"id": job, "schedule": "sun 04:00", "storage": layout.BackupStorage, "guests": []any{name}, "enabled": false, "comment": "made by the live tests"})
	changed := suite.Call(t, "backup_job_update", map[string]any{"id": job, "schedule": "sun 05:00", "keep": "keep-last=1"})
	got := acctest.Object(t, changed["job"], "job")
	if vmids, ok := got["vmids"].([]any); !ok || len(vmids) != 1 || acctest.Num(t, vmids[0], "vmid") != vmid || got["schedule"] != "sun 05:00" {
		t.Errorf("backup_job_update = %v", changed)
	}
	if asked := suite.Call(t, "backup_job_delete", map[string]any{"id": job}); acctest.BoolOf(asked["removed"]) || len(acctest.Strs(t, asked["would_go"], "would_go")) != 1 {
		t.Errorf("backup_job_delete without confirm = %v", asked)
	}
	if got := suite.Call(t, "backup_job_delete", map[string]any{"id": job, "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("backup_job_delete = %v", got)
	}

	asked := suite.Call(t, "guest_delete", map[string]any{"guest": name})
	if acctest.BoolOf(asked["removed"]) || !strings.Contains(strings.Join(acctest.Strs(t, asked["would_go"], "would_go"), "; "), "the virtual machine 950 (scratch) and its settings") {
		t.Errorf("guest_delete without confirm = %v", asked)
	}
	if got := suite.Call(t, "guest_delete", map[string]any{"guest": name, "purge": true, "confirm": true, "wait": 300}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("guest_delete = %v", got)
	}
	if got := suite.Call(t, "pool_delete", map[string]any{"pool": pool, "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("pool_delete = %v", got)
	}
}

//go:build acceptance

package tools_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// The folder storage made here, and the id of db restored from a backup on it.
const (
	labDir     = "lab-dir"
	restoredID = 150
)

// backupsOf are db's backups on the folder storage, newest first.
func backupsOf(t *testing.T) []string {
	t.Helper()

	items := acctest.Rows(t, suite.Call(t, "storage_content", map[string]any{"storage": labDir, "content": "backup"})["items"], "items")
	volids := make([]string, 0, len(items))
	for _, item := range items {
		volids = append(volids, acctest.Str(item["volid"]))
	}

	return volids
}

// A folder storage is found and added, changed, downloaded to and backed up to twice; the older backup is pruned and the newer protected, read and
// restored as a new guest, whose disk is grown and moved, which is started and shut down with others, and removed; then the storage goes.
//
//nolint:paralleltest // the tests share one PVE
func TestAStorageIsAddedBackedUpToRestoredFromAndRemoved(t *testing.T) {
	removeLater(t, "guest_delete", map[string]any{"guest": "150", "confirm": true, "wait": 300}, "no such guest", "there is no guest")
	removeLater(t, "storage_remove", map[string]any{"storage": labDir, "confirm": true}, "there is no storage")

	if found := acctest.Rows(t, suite.Call(t, "storage_scan", map[string]any{"node": layout.Node, "kind": "lvm"})["found"], "found"); !slices.ContainsFunc(found, func(f map[string]any) bool { return f["vg"] == "pve" }) {
		t.Errorf("storage_scan = %v", found)
	}

	added := suite.Call(t, "storage_add", map[string]any{"name": labDir, "type": "dir", "settings": map[string]any{"path": "/var/lib/" + labDir, "content": "iso,vztmpl,backup,rootdir,images", "nodes": layout.Node}})
	if s := acctest.Object(t, added["storage"], "storage"); s["type"] != "dir" || added["note"] != nil {
		t.Fatalf("storage_add = %v", added)
	}
	if out := suite.Call(t, "storage_update", map[string]any{"storage": labDir, "settings": map[string]any{"prune-backups": "keep-last=5"}}); acctest.Object(t, out["storage"], "storage")["keep"] != "keep-last=5" {
		t.Errorf("storage_update = %v", out)
	}

	// a container template Proxmox offers, downloaded from its address rather than by name
	offered := acctest.Rows(t, suite.Call(t, "template_list", map[string]any{"name": "alpine", "section": "system"})["templates"], "templates")
	if len(offered) == 0 {
		t.Fatal("Proxmox offers no alpine template")
	}
	name := acctest.Str(offered[0]["template"])
	got := suite.Call(t, "storage_download", map[string]any{"storage": labDir, "url": "http://download.proxmox.com/images/system/" + name, "wait": 600})
	if got["volid"] != labDir+":vztmpl/"+name {
		t.Fatalf("storage_download = %v", got)
	}
	if gone := suite.Call(t, "storage_volume_delete", map[string]any{"volid": got["volid"], "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("removing the template = %v", gone)
	}

	for range 2 {
		suite.Call(t, "backup_run", map[string]any{"guest": layout.DBName, "storage": labDir, "wait": 600})
	}
	backups := backupsOf(t)
	if len(backups) != 2 {
		t.Fatalf("db's backups = %v", backups)
	}
	pruned := suite.Call(t, "backup_prune", map[string]any{"storage": labDir, "guest": layout.DBName, "keep": "keep-last=1", "confirm": true, "wait": 120})
	if !acctest.BoolOf(pruned["removed"]) || !slices.Equal(backupsOf(t), backups[:1]) {
		t.Errorf("backup_prune = %v", pruned)
	}
	newest := backups[0]
	if out := suite.Call(t, "storage_volume_update", map[string]any{"volid": newest, "notes": "kept by the live tests", "protected": true}); acctest.Object(t, out["volume"], "volume")["protected"] != "1" {
		t.Errorf("storage_volume_update = %v", out)
	}
	if msg := suite.CallErr(t, "storage_volume_delete", map[string]any{"volid": newest, "confirm": true}); !strings.Contains(msg, "is protected") {
		t.Errorf("removing a protected backup = %q", msg)
	}
	if lines := acctest.Strs(t, suite.Call(t, "backup_config", map[string]any{"volid": newest})["config"], "config"); !slices.Contains(lines, "hostname: "+layout.DBName) {
		t.Errorf("backup_config = %v", lines)
	}

	restored := suite.Call(t, "guest_restore", map[string]any{"backup": newest, "vmid": restoredID, "name": "db-copy", "storage": layout.DBRootStorage, "unique": true, "wait": 600})
	if g := acctest.Object(t, restored["guest"], "guest"); acctest.Num(t, g["vmid"], "vmid") != restoredID || g["name"] != "db-copy" {
		t.Fatalf("guest_restore = %v", restored)
	}
	if out := suite.Call(t, "guest_disk_resize", map[string]any{"guest": "150", "disk": "rootfs", "size": "2G", "wait": 120}); !strings.Contains(acctest.Str(out["disk"]), "size=2G") {
		t.Errorf("guest_disk_resize = %v", out)
	}
	if out := suite.Call(t, "guest_disk_move", map[string]any{"guest": "150", "disk": "rootfs", "storage": labDir, "delete_source": true, "wait": 600}); !strings.HasPrefix(acctest.Str(out["disk"]), labDir+":") {
		t.Errorf("guest_disk_move = %v", out)
	}

	started := suite.Call(t, "guest_bulk", map[string]any{"action": "start", "guests": []any{"150", layout.WebName}, "wait": 300})
	if rows := acctest.Rows(t, started["guests"], "guests"); len(rows) != 2 || slices.ContainsFunc(rows, func(g map[string]any) bool { return g["status"] != "running" }) || !strings.Contains(acctest.Str(started["note"]), "is running already") {
		t.Errorf("guest_bulk start = %v", started)
	}
	shut := suite.Call(t, "guest_bulk", map[string]any{"action": "shutdown", "guests": []any{"150"}, "force_stop": true, "timeout": 60, "wait": 300})
	if rows := acctest.Rows(t, shut["guests"], "guests"); len(rows) != 1 || rows[0]["status"] != "stopped" {
		t.Errorf("guest_bulk shutdown = %v", shut)
	}
	if gone := suite.Call(t, "guest_delete", map[string]any{"guest": "150", "confirm": true, "wait": 300}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("guest_delete = %v", gone)
	}

	// web is a machine with no system in it, so no agent answers
	if agent := suite.Call(t, "guest_agent", map[string]any{"guest": layout.WebName}); acctest.BoolOf(agent["running"]) || !strings.Contains(acctest.Str(agent["note"]), "does not answer") {
		t.Errorf("guest_agent = %v", agent)
	}

	suite.Call(t, "storage_volume_update", map[string]any{"volid": newest, "protected": false})
	if gone := suite.Call(t, "storage_volume_delete", map[string]any{"volid": newest, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("removing the backup = %v", gone)
	}
	if gone := suite.Call(t, "storage_remove", map[string]any{"storage": labDir, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("storage_remove = %v", gone)
	}
}

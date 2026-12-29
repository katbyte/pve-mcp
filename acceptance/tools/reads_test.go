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

// The tests share one PVE, which an emulated machine runs slowly, so they run one at a time, in the order of their files.

// rowsBy is a list's rows by the value of one of their fields, as text.
func rowsBy(t *testing.T, rows any, field string) map[string]map[string]any {
	t.Helper()

	out := map[string]map[string]any{}
	for _, row := range acctest.Rows(t, rows, field) {
		key := acctest.Str(row[field])
		if key == "" {
			key = strconv.Itoa(acctest.NumOr0(row[field]))
		}
		out[key] = row
	}

	return out
}

// server_info says which PVE this is: its version, the cluster cluster_test made of both nodes, up, and a token that may do everything.
//
//nolint:paralleltest // see above
func TestServerInfoSaysWhichPVEThisIs(t *testing.T) {
	got := suite.Call(t, "server_info", nil)

	if !strings.HasPrefix(acctest.Str(got["version"]), "9.") || acctest.NumOr0(got["nodes"]) != 2 || acctest.NumOr0(got["nodes_online"]) != 2 || !acctest.BoolOf(got["quorate"]) || got["cluster"] != layout.Cluster {
		t.Errorf("server_info = %v", got)
	}
	if privileges := acctest.Strs(t, got["privileges"], "privileges"); !slices.Contains(privileges, "Sys.Audit") || !slices.Contains(privileges, "VM.PowerMgmt") || got["note"] != nil {
		t.Errorf("root's token may do %v, and is told %v", privileges, got["note"])
	}
	if acctest.Str(got["pve_mcp_version"]) == "" {
		t.Errorf("this server's build reads as %v", got["pve_mcp_version"])
	}
}

// The user who may only read sees everything and may change nothing.
//
//nolint:paralleltest // see above
func TestTheReaderSeesEverythingAndChangesNothing(t *testing.T) {
	reader := asReader(t)

	got := reader.Call(t, "server_info", nil)
	if privileges := acctest.Strs(t, got["privileges"], "privileges"); !slices.Contains(privileges, "VM.Audit") || slices.Contains(privileges, "VM.PowerMgmt") || got["note"] != nil {
		t.Errorf("the reader may do %v, and is told %v", privileges, got["note"])
	}
	if guests := acctest.Rows(t, reader.Call(t, "guest_list", nil)["guests"], "guests"); len(guests) != 3 {
		t.Errorf("the reader sees the guests %v", guests)
	}
	if c := reader.Call(t, "cluster_get", nil); c["cluster"] != layout.Cluster || len(acctest.Rows(t, c["nodes"], "nodes")) != 2 {
		t.Errorf("the reader sees the cluster as %v", c)
	}
	if names := reader.ToolNames(t); slices.Contains(names, "guest_start") {
		t.Errorf("the reader was given the tools that change something: %v", names)
	}
}

// node_list names both nodes, up, pve1 with the fingerprint the tests trust it by; node_get describes it.
//
//nolint:paralleltest // see above
func TestTheNodesAreListedAndDescribed(t *testing.T) {
	nodes := rowsBy(t, suite.Call(t, "node_list", nil)["nodes"], "node")
	if n := nodes[layout.Node]; len(nodes) != 2 || !acctest.BoolOf(n["online"]) || n["fingerprint"] != test.fingerprint || acctest.NumOr0(n["cpus"]) < 1 || !acctest.BoolOf(nodes[layout.Second]["online"]) {
		t.Errorf("nodes = %v, want %s and %s up, %s with the fingerprint %s", nodes, layout.Node, layout.Second, layout.Node, test.fingerprint)
	}

	got := suite.Call(t, "node_get", map[string]any{"node": layout.Node})
	if !strings.HasPrefix(acctest.Str(got["version"]), "pve-manager/9.") || acctest.NumOr0(got["cores"]) < 1 || acctest.DecimalOr0(got["memory_bytes"]) < 1<<30 || acctest.Str(got["kernel"]) == "" {
		t.Errorf("node_get = %v", got)
	}
}

// The guests are as setting up made them: web running and tagged, db a stopped container in the pool, and the template.
//
//nolint:paralleltest // see above
func TestTheGuestsAreListedAsTheyWereMade(t *testing.T) {
	guests := rowsBy(t, suite.Call(t, "guest_list", nil)["guests"], "vmid")
	web, db, template := guests[strconv.Itoa(layout.WebVM)], guests[strconv.Itoa(layout.DB)], guests[strconv.Itoa(layout.TemplateVM)]

	if web["type"] != "qemu" || web["status"] != "running" || !slices.Equal(acctest.Strs(t, web["tags"], "tags"), []string{layout.Tag}) || web["node"] != layout.Node {
		t.Errorf("web = %v", web)
	}
	if db["type"] != "lxc" || db["name"] != layout.DBName || db["pool"] != layout.Pool {
		t.Errorf("db = %v", db)
	}
	if !acctest.BoolOf(template["template"]) || !acctest.IsBool(web["template"], false) {
		t.Errorf("the template = %v", template)
	}

	if tagged := acctest.Rows(t, suite.Call(t, "guest_list", map[string]any{"tag": layout.Tag})["guests"], "guests"); len(tagged) != 1 {
		t.Errorf("the guests tagged %s = %v", layout.Tag, tagged)
	}
}

// guest_get gives a guest's whole setup: a virtual machine's and a container's, each in its own words.
//
//nolint:paralleltest // see above
func TestAGuestsWholeSetupIsRead(t *testing.T) {
	web := suite.Call(t, "guest_get", map[string]any{"guest": layout.WebName})
	if config := acctest.Object(t, web["config"], "config"); config["name"] != layout.WebName || config["memory"] != "64" || config["kvm"] != "0" || !acctest.IsBool(web["on_boot"], false) {
		t.Errorf("web = %v", web)
	}

	db := suite.Call(t, "guest_get", map[string]any{"guest": strconv.Itoa(layout.DB)})
	if config := acctest.Object(t, db["config"], "config"); config["hostname"] != layout.DBName || !strings.HasPrefix(acctest.Str(config["rootfs"]), layout.DBRootStorage+":") || !acctest.BoolOf(db["on_boot"]) {
		t.Errorf("db = %v", db)
	}
}

// The storages the installer made are listed with what they hold, reachable and with room.
//
//nolint:paralleltest // see above
func TestTheStoragesAreListed(t *testing.T) {
	storages := rowsBy(t, suite.Call(t, "storage_list", nil)["storages"], "storage")

	local, lvm := storages[layout.BackupStorage], storages[layout.DBRootStorage]
	if local["type"] != "dir" || !slices.Contains(acctest.Strs(t, local["content"], "content"), "backup") || local["path"] == nil {
		t.Errorf("local = %v", local)
	}
	if lvm["type"] != "lvmthin" || !slices.Contains(acctest.Strs(t, lvm["content"], "content"), "rootdir") {
		t.Errorf("local-lvm = %v", lvm)
	}
	// each storage is a node's own, so each node of the cluster has one, and reaches it
	for name, s := range storages {
		usage := acctest.Rows(t, s["usage"], "usage")
		if len(usage) != len(layout.Nodes) {
			t.Errorf("%s's usage = %v, want one for each node", name, usage)
		}
		for _, u := range usage {
			if !acctest.BoolOf(u["active"]) || acctest.DecimalOr0(u["total_bytes"]) <= 0 {
				t.Errorf("%s's usage on %v = %v", name, u["node"], u)
			}
		}
	}

	items := acctest.Rows(t, suite.Call(t, "storage_content", map[string]any{"storage": layout.TemplateFolder, "content": "vztmpl"})["items"], "items")
	if len(items) != 1 || !strings.Contains(acctest.Str(items[0]["volid"]), layout.DBTemplate) {
		t.Errorf("the container templates = %v", items)
	}
}

// The backup jobs are as made, 1 and 0 read as yes and no and the keep rule's numbers read from text, and each says which guests it takes.
//
//nolint:paralleltest // see above
func TestTheBackupJobsAreListed(t *testing.T) {
	jobs := rowsBy(t, suite.Call(t, "backup_job_list", nil)["jobs"], "id")

	nightly, weekly := jobs[layout.Nightly], jobs[layout.PoolJob]
	if !acctest.BoolOf(nightly["enabled"]) || nightly["selection"] != "all" || nightly["keep"] != layout.BackupKeep || nightly["schedule"] != layout.NightlySchedule || nightly["next_run"] == nil {
		t.Errorf("nightly = %v", nightly)
	}
	if !acctest.IsBool(weekly["enabled"], false) || weekly["selection"] != "pool" || weekly["pool"] != layout.Pool || weekly["mode"] != "stop" {
		t.Errorf("lab-weekly = %v", weekly)
	}

	guests := rowsBy(t, suite.Call(t, "backup_job_get", map[string]any{"id": layout.PoolJob})["guests"], "vmid")
	if len(guests) != 1 || guests[strconv.Itoa(layout.DB)] == nil {
		t.Fatalf("lab-weekly takes %v, want db alone", guests)
	}
	if disks := acctest.Rows(t, guests[strconv.Itoa(layout.DB)]["disks"], "disks"); len(disks) == 0 || disks[0]["disk"] != "rootfs" || !acctest.BoolOf(disks[0]["included"]) {
		t.Errorf("db's disks in lab-weekly = %v", disks)
	}
}

// guest_backups finds web's backup that setting up took, named as Proxmox Backup Server names one, and the task that took it.
//
//nolint:paralleltest // see above
func TestAGuestsBackupIsFoundAndFollowed(t *testing.T) {
	got := suite.Call(t, "guest_backups", map[string]any{"guest": layout.WebName})

	backups := acctest.Rows(t, got["backups"], "backups")
	if got["backup_type"] != "vm" || got["backup_id"] != strconv.Itoa(layout.WebVM) || len(backups) == 0 || got["note"] != nil {
		t.Fatalf("web's backups = %v", got)
	}
	if b := backups[0]; b["storage"] != layout.BackupStorage || b["backup_type"] != "vm" || b["backup_time"] != got["newest"] || !strings.Contains(acctest.Str(b["notes"]), layout.WebName) || b["node"] != layout.Node {
		t.Errorf("web's newest backup = %v", b)
	}
	if jobs := acctest.Rows(t, got["jobs"], "jobs"); len(jobs) != 1 || jobs[0]["id"] != layout.Nightly {
		t.Errorf("the jobs that take web = %v", jobs)
	}

	tasks := acctest.Rows(t, suite.Call(t, "task_list", map[string]any{"type": "vzdump", "vmid": layout.WebVM})["tasks"], "tasks")
	if len(tasks) == 0 || !acctest.BoolOf(tasks[0]["ok"]) || tasks[0]["worker_id"] != strconv.Itoa(layout.WebVM) {
		t.Fatalf("web's backup tasks = %v", tasks)
	}
	upid := acctest.Str(tasks[0]["upid"])

	if task := suite.Call(t, "task_get", map[string]any{"upid": upid}); task["status"] != "OK" || !acctest.BoolOf(task["ok"]) || task["ended"] == nil || task["type"] != "vzdump" {
		t.Errorf("task_get = %v", task)
	}
	if lines := acctest.Strs(t, suite.Call(t, "task_log", map[string]any{"upid": upid, "tail": 3})["lines"], "lines"); len(lines) != 3 || !strings.Contains(strings.Join(lines, "\n"), "TASK OK") {
		t.Errorf("the backup's last lines = %v", lines)
	}
}

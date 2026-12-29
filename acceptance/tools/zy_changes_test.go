//go:build acceptance

package tools_test

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// db, a container, is started, rebooted, shut down, started and stopped, each followed to its end; each change answers how the guest is after it. A
// dry run first changes nothing.
//
//nolint:paralleltest // the tests share one PVE
func TestAContainerIsStartedRebootedAndStopped(t *testing.T) {
	db := map[string]any{"guest": layout.DBName, "wait": 300}

	if got := suite.Call(t, "guest_start", map[string]any{"guest": layout.DBName, "dry_run": true}); got["status"] != "stopped" || got["task"] != nil || len(acctest.Strs(t, got["changes"], "changes")) != 1 {
		t.Fatalf("a dry run = %v", got)
	}

	for _, step := range []struct {
		tool, want string
	}{
		{"guest_start", "running"},
		{"guest_reboot", "running"},
		{"guest_shutdown", "stopped"},
		{"guest_start", "running"},
		{"guest_stop", "stopped"},
	} {
		got := suite.Call(t, step.tool, db)
		task := acctest.Object(t, got["task"], "task")
		if got["status"] != step.want || !acctest.BoolOf(task["ok"]) || task["worker_id"] != strconv.Itoa(layout.DB) {
			t.Fatalf("%s = %v, want %s", step.tool, got, step.want)
		}
	}

	if got := suite.Call(t, "guest_stop", db); got["status"] != "stopped" || got["task"] != nil {
		t.Errorf("stopping a stopped guest = %v, want it left alone", got)
	}
}

// A snapshot of db is taken, gone back to and removed, and the list says so after each.
//
//nolint:paralleltest // the tests share one PVE
func TestASnapshotIsTakenGoneBackToAndRemoved(t *testing.T) {
	names := func(got map[string]any) []string {
		rows := acctest.Rows(t, got["snapshots"], "snapshots")
		out := make([]string, 0, len(rows))
		for _, s := range rows {
			out = append(out, acctest.Str(s["snapshot"]))
		}

		return out
	}

	taken := suite.Call(t, "guest_snapshot_create", map[string]any{"guest": layout.DBName, "snapshot": "before-change", "description": "taken by the live tests", "wait": 300})
	if got := names(taken); !slices.Equal(got, []string{"before-change"}) || !acctest.BoolOf(acctest.Object(t, taken["task"], "task")["ok"]) {
		t.Fatalf("taking a snapshot = %v", taken)
	}
	if got := names(suite.Call(t, "guest_snapshot_list", map[string]any{"guest": layout.DBName})); !slices.Equal(got, []string{"before-change"}) {
		t.Errorf("db's snapshots = %v", got)
	}
	noted := suite.Call(t, "guest_snapshot_update", map[string]any{"guest": layout.DBName, "snapshot": "before-change", "description": "changed by the live tests"})
	if rows := acctest.Rows(t, noted["snapshots"], "snapshots"); len(rows) != 1 || strings.TrimSpace(acctest.Str(rows[0]["description"])) != "changed by the live tests" {
		t.Errorf("guest_snapshot_update = %v", noted)
	}

	if asked := suite.Call(t, "guest_snapshot_rollback", map[string]any{"guest": layout.DBName, "snapshot": "before-change"}); !acctest.IsBool(asked["rolled_back"], false) || asked["task"] != nil {
		t.Errorf("going back without confirm = %v", asked)
	}
	back := suite.Call(t, "guest_snapshot_rollback", map[string]any{"guest": layout.DBName, "snapshot": "before-change", "confirm": true, "wait": 300})
	if !acctest.BoolOf(back["rolled_back"]) || !acctest.BoolOf(acctest.Object(t, back["task"], "task")["ok"]) || !slices.Equal(names(back), []string{"before-change"}) {
		t.Errorf("going back = %v", back)
	}

	if asked := suite.Call(t, "guest_snapshot_delete", map[string]any{"guest": layout.DBName, "snapshot": "before-change"}); !acctest.IsBool(asked["removed"], false) || asked["task"] != nil {
		t.Errorf("removing without confirm = %v", asked)
	}
	gone := suite.Call(t, "guest_snapshot_delete", map[string]any{"guest": layout.DBName, "snapshot": "before-change", "confirm": true, "wait": 300})
	if !acctest.BoolOf(gone["removed"]) || !acctest.BoolOf(acctest.Object(t, gone["task"], "task")["ok"]) || gone["snapshots"] != nil {
		t.Errorf("removing it = %v", gone)
	}
}

// db is backed up now, to the storage the jobs use, and guest_backups finds the backup, newest.
//
//nolint:paralleltest // the tests share one PVE
func TestAGuestIsBackedUpNow(t *testing.T) {
	ran := suite.Call(t, "backup_run", map[string]any{"guest": layout.DBName, "storage": layout.BackupStorage, "notes": "by the live tests", "wait": 600})
	if task := acctest.Object(t, ran["task"], "task"); !acctest.BoolOf(task["ok"]) || task["type"] != "vzdump" || task["worker_id"] != strconv.Itoa(layout.DB) {
		t.Fatalf("backup_run = %v", ran)
	}

	got := suite.Call(t, "guest_backups", map[string]any{"guest": layout.DBName})
	backups := acctest.Rows(t, got["backups"], "backups")
	if len(backups) == 0 || backups[0]["backup_type"] != "ct" || backups[0]["notes"] != "by the live tests" || backups[0]["backup_time"] != got["newest"] {
		t.Errorf("db's backups = %v", got)
	}
}

// A task that runs is stopped: web has no system to heed being asked to shut down, so the task asking waits, and is stopped.
//
//nolint:paralleltest // the tests share one PVE
func TestATaskThatRunsIsStopped(t *testing.T) {
	asked := suite.Call(t, "guest_shutdown", map[string]any{"guest": layout.WebName, "wait": 2})
	task := acctest.Object(t, asked["task"], "task")
	if task["status"] != "running" || asked["status"] != "running" {
		t.Fatalf("asking web to shut down = %v, want the task still waiting", asked)
	}

	stopped := acctest.Object(t, suite.Call(t, "task_stop", map[string]any{"upid": task["upid"]})["task"], "task")
	if stopped["ended"] == nil || !acctest.IsBool(stopped["ok"], false) {
		t.Errorf("task_stop = %v", stopped)
	}
	if again := suite.Call(t, "task_stop", map[string]any{"upid": task["upid"]}); acctest.Object(t, again["task"], "task")["status"] != stopped["status"] || len(acctest.Strs(t, again["changes"], "changes")) != 0 {
		t.Errorf("stopping it again = %v", again)
	}
	if web := suite.Call(t, "guest_get", map[string]any{"guest": layout.WebName}); web["status"] != "running" {
		t.Errorf("web is %v after its shutdown was stopped", web["status"])
	}
}

// A copy of the template is started, paused and resumed, reset, and put to disk and brought back, each followed to its end, and refuses a reboot
// while paused; then it is stopped and removed.
//
//nolint:paralleltest // the tests share one PVE
func TestAMachineIsPausedResetAndPutToDisk(t *testing.T) {
	const name, vmid = "pauser", 951
	suite.DeleteLaterIfThere(t, "guest_delete", map[string]any{"guest": strconv.Itoa(vmid), "purge": true, "confirm": true, "wait": 300}, "no guest in the cluster has")
	machine := func(more map[string]any) map[string]any {
		args := map[string]any{"guest": name, "wait": 300}
		maps.Copy(args, more)

		return args
	}

	suite.Call(t, "guest_clone", map[string]any{"guest": layout.Template, "name": name, "vmid": vmid, "node": layout.Node, "wait": 300})
	if got := suite.Call(t, "guest_start", machine(nil)); got["status"] != "running" {
		t.Fatalf("guest_start = %v", got)
	}
	for _, step := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"guest_suspend", nil, "paused"},
		{"guest_resume", nil, "running"},
		{"guest_reset", nil, "running"},
		{"guest_suspend", map[string]any{"to_disk": true, "state_storage": layout.DBRootStorage}, "hibernated"},
		{"guest_resume", nil, "running"},
	} {
		got := suite.Call(t, step.tool, machine(step.args))
		if got["status"] != step.want || !acctest.BoolOf(acctest.Object(t, got["task"], "task")["ok"]) {
			t.Fatalf("%s %v = %v, want %s", step.tool, step.args, got, step.want)
		}
		if step.want == "paused" {
			if msg := suite.CallErr(t, "guest_reboot", machine(nil)); !strings.Contains(msg, "is paused") {
				t.Errorf("rebooting a paused machine = %q", msg)
			}
		}
	}

	// a machine brought back from disk holds its lock a moment after its task ends, so it is stopped once PVE lets go
	stopped := acctest.EventuallyWithin(2*time.Minute, func() bool {
		got, err := suite.Invoke("guest_stop", machine(nil))

		return err == nil && got["status"] == "stopped"
	})
	if !stopped {
		t.Error("the machine brought back from disk could not be stopped within two minutes")
	}
}

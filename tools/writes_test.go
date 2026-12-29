package tools

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// writes is the options a test of a change runs with.
var writes = Options{EnableWrite: true, EnableDelete: true}

// ended makes a task the canned PVE started end OK once it is asked how it is, as a node does a moment after.
func ended(p *pvetest.Server, upid, kind, id string) {
	p.Answer("GET /nodes/pve1/tasks/"+upid+"/status", `{"upid":"`+upid+`","node":"pve1","status":"stopped","exitstatus":"OK","type":"`+kind+`","id":"`+id+`","user":"root@pam"}`)
	p.Answer("GET /nodes/pve1/tasks", `[]`)
}

// A guest that is already as asked is left alone: no task is started.
func TestAGuestAlreadyAsAskedIsLeftAlone(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/qemu/100/status/current", `{"status":"running","vmid":100}`)
	got := session(t, p, writes).Call(t, "guest_start", map[string]any{"guest": "web"})

	if got["status"] != "running" || got["task"] != nil || slices.ContainsFunc(p.Calls(), func(c string) bool { return strings.HasPrefix(c, "POST ") }) {
		t.Errorf("starting a running guest = %v, calls %v", got, p.Calls())
	}
}

// guest_stop starts the task, follows it to its end, and reads the guest's state after.
func TestAGuestIsStoppedAndFollowedToTheEnd(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := pvetest.UPID("pve1", "qmstop", "100", "root@pam!mcp", time.Now().Unix())
	p.Answer("GET /nodes/pve1/qemu/100/status/current", `{"status":"running","vmid":100}`)
	p.Answer("POST /nodes/pve1/qemu/100/status/stop", `"`+upid+`"`)
	p.Then("POST /nodes/pve1/qemu/100/status/stop", func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/qemu/100/status/current", `{"status":"stopped","vmid":100}`)
		ended(p, upid, "qmstop", "100")
	})
	got := session(t, p, writes).Call(t, "guest_stop", map[string]any{"guest": "100"})

	task := acctest.Object(t, got["task"], "task")
	if got["status"] != "stopped" || task["upid"] != upid || !acctest.BoolOf(task["ok"]) || task["type"] != "qmstop" || task["user"] != "root@pam!mcp" {
		t.Errorf("guest_stop = %v", got)
	}
}

// A running guest is asked to shut down, and followed until it has; task_get then says how its task ended.
func TestAGuestIsShutDownAndItsTaskRead(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := pvetest.UPID("pve1", "vzshutdown", "101", "root@pam!mcp", time.Now().Unix())
	p.Answer("GET /nodes/pve1/lxc/101/status/current", `{"status":"running","vmid":101}`)
	p.Answer("POST /nodes/pve1/lxc/101/status/shutdown", `"`+upid+`"`)
	p.Then("POST /nodes/pve1/lxc/101/status/shutdown", func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/lxc/101/status/current", `{"status":"stopped","vmid":101}`)
		ended(p, upid, "vzshutdown", "101")
	})
	s := session(t, p, writes)

	if got := s.Call(t, "guest_shutdown", map[string]any{"guest": "db", "wait": 30}); got["status"] != "stopped" {
		t.Errorf("guest_shutdown = %v", got)
	}
	if task := s.Call(t, "task_get", map[string]any{"upid": upid}); !acctest.BoolOf(task["ok"]) || task["type"] != "vzshutdown" || task["ended"] == nil {
		t.Errorf("task_get = %v", task)
	}
}

// A stopped guest is not rebooted: the refusal says to start it.
func TestAStoppedGuestIsNotRebooted(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/lxc/101/status/current", `{"status":"stopped","vmid":101}`)
	msg := session(t, p, writes).CallErr(t, "guest_reboot", map[string]any{"guest": "db"})

	if !strings.Contains(msg, "101 (db) is stopped, and only a running guest is rebooted: guest_start starts it") {
		t.Errorf("rebooting a stopped guest = %q", msg)
	}
}

// backup_run backs a guest up to a storage that holds backups, and refuses one that does not.
func TestAGuestIsBackedUpToAStorageThatHoldsBackups(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := pvetest.UPID("pve1", "vzdump", "100", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /nodes/pve1/vzdump", `"`+upid+`"`)
	p.Answer("GET /nodes/pve1/tasks/"+upid+"/status", `{"upid":"`+upid+`","status":"running"}`)
	s := session(t, p, writes)

	if msg := s.CallErr(t, "backup_run", map[string]any{"guest": "web", "storage": "local-lvm"}); !strings.Contains(msg, "storage local-lvm does not hold backups, it holds images, rootdir") {
		t.Errorf("a storage that holds no backups = %q", msg)
	}

	if got := s.Call(t, "backup_run", map[string]any{"guest": "web", "storage": "pbs1", "dry_run": true}); !acctest.BoolOf(got["dry_run"]) || !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"would back up 100 (web) to pbs1, in snapshot mode"}) || len(p.Requests("POST /nodes/pve1/vzdump")) != 0 {
		t.Errorf("a dry run = %v", got)
	}

	got := s.Call(t, "backup_run", map[string]any{"guest": "web", "storage": "pbs1", "notes": "before the upgrade", "protected": true})
	if task := acctest.Object(t, got["task"], "task"); task["upid"] != upid || task["status"] != "running" || !acctest.IsBool(task["ok"], false) || !strings.Contains(acctest.Str(got["note"]), "still running") {
		t.Errorf("backup_run = %v", got)
	}
	sent := p.Last("POST /nodes/pve1/vzdump")
	if sent.Sent("vmid") != `"100"` || sent.Sent("storage") != `"pbs1"` || sent.Sent("mode") != `"snapshot"` || sent.Sent("notes-template") != `"before the upgrade"` || sent.Sent("protected") != "true" {
		t.Errorf("the backup was asked for with %s", sent.Body)
	}
}

// task_stop leaves a task that has ended, and stops one that runs.
func TestATaskIsStoppedOnlyWhileItRuns(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	done := pvetest.UPID("pve1", "vzdump", "", "root@pam", time.Now().Add(-time.Hour).Unix())
	running := pvetest.UPID("pve1", "imgcopy", "", "root@pam", time.Now().Add(-time.Hour).Unix())
	ended(p, done, "vzdump", "")
	p.Answer("GET /nodes/pve1/tasks/"+running+"/status", `{"status":"running"}`)
	p.Answer("DELETE /nodes/pve1/tasks/"+running, `null`)
	p.Then("DELETE /nodes/pve1/tasks/"+running, func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/tasks/"+running+"/status", `{"status":"stopped","exitstatus":"interrupted by signal"}`)
	})
	s := session(t, p, writes)

	if got := s.Call(t, "task_stop", map[string]any{"upid": done}); !acctest.BoolOf(acctest.Object(t, got["task"], "task")["ok"]) || len(acctest.Strs(t, got["changes"], "changes")) != 0 || len(p.Requests("DELETE /nodes/pve1/tasks/"+done)) != 0 {
		t.Errorf("stopping a task that ended = %v", got)
	}
	if got := s.Call(t, "task_stop", map[string]any{"upid": running, "dry_run": true}); !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"would stop the task imgcopy on pve1, running since " + acctest.Str(acctest.Object(t, got["task"], "task")["started"])}) || len(p.Requests("DELETE /nodes/pve1/tasks/"+running)) != 0 {
		t.Errorf("a dry run = %v", got)
	}
	got := s.Call(t, "task_stop", map[string]any{"upid": running})
	if task := acctest.Object(t, got["task"], "task"); task["status"] != "interrupted by signal" || !acctest.IsBool(task["ok"], false) || len(p.Requests("DELETE /nodes/pve1/tasks/"+running)) != 1 {
		t.Errorf("stopping a running task = %v", got)
	}
}

// Snapshots are listed without the guest as it is now, and a name PVE would refuse, or a snapshot the guest does not have, is refused first.
func TestSnapshotsAreListedAndCheckedBeforeAChange(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/qemu/100/snapshot", `[
		{"name":"before-upgrade","snaptime":1766300000,"description":"pre 2.0\n","vmstate":1},
		{"name":"current","parent":"before-upgrade","running":1}]`)
	s := session(t, p, writes)

	rows := acctest.Rows(t, s.Call(t, "guest_snapshot_list", map[string]any{"guest": "web"})["snapshots"], "snapshots")
	if len(rows) != 1 || rows[0]["snapshot"] != "before-upgrade" || !acctest.BoolOf(rows[0]["memory"]) || rows[0]["description"] != "pre 2.0" {
		t.Errorf("snapshots = %v", rows)
	}
	if msg := s.CallErr(t, "guest_snapshot_create", map[string]any{"guest": "web", "snapshot": "1st"}); !strings.Contains(msg, "a name is a letter") {
		t.Errorf("a bad name = %q", msg)
	}
	if msg := s.CallErr(t, "guest_snapshot_rollback", map[string]any{"guest": "web", "snapshot": "nope"}); !strings.Contains(msg, `100 (web) has no snapshot "nope"; it has before-upgrade`) {
		t.Errorf("rolling back to a snapshot that is not there = %q", msg)
	}
	if msg := s.CallErr(t, "guest_snapshot_create", map[string]any{"guest": "db", "snapshot": "with-memory", "memory": true}); !strings.Contains(msg, "a container's snapshot cannot hold its memory") {
		t.Errorf("a container's snapshot with memory = %q", msg)
	}
	if msg := s.CallErr(t, "guest_snapshot_create", map[string]any{"guest": "web", "snapshot": "before-upgrade"}); !strings.Contains(msg, `already has a snapshot "before-upgrade"`) {
		t.Errorf("a snapshot named as one the guest has = %q", msg)
	}
	if got := s.Call(t, "guest_snapshot_create", map[string]any{"guest": "web", "snapshot": "tidy", "memory": true, "dry_run": true}); !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"would take the snapshot tidy of 100 (web), with its memory"}) {
		t.Errorf("a dry run = %v", got)
	}
	if calls := p.Calls(); slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "POST ") || strings.HasPrefix(c, "DELETE ") }) {
		t.Errorf("a refused change was sent: %v", calls)
	}
}

// A snapshot is taken with what it was asked for, and the guest's snapshots are read after.
func TestASnapshotIsTaken(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := pvetest.UPID("pve1", "qmsnapshot", "100", "root@pam", time.Now().Unix())
	p.Answer("GET /nodes/pve1/qemu/100/snapshot", `[{"name":"current"}]`)
	p.Answer("POST /nodes/pve1/qemu/100/snapshot", `"`+upid+`"`)
	p.Then("POST /nodes/pve1/qemu/100/snapshot", func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/qemu/100/snapshot", `[{"name":"tidy","snaptime":1766300000},{"name":"current","parent":"tidy"}]`)
		ended(p, upid, "qmsnapshot", "100")
	})
	got := session(t, p, writes).Call(t, "guest_snapshot_create", map[string]any{"guest": "web", "snapshot": "tidy", "memory": true})

	if rows := acctest.Rows(t, got["snapshots"], "snapshots"); len(rows) != 1 || rows[0]["snapshot"] != "tidy" {
		t.Errorf("guest_snapshot_create = %v", got)
	}
	if sent := p.Last("POST /nodes/pve1/qemu/100/snapshot"); sent.Sent("snapname") != `"tidy"` || sent.Sent("vmstate") != "true" {
		t.Errorf("the snapshot was asked for with %s", sent.Body)
	}
}

// Going back to a snapshot without confirm says what would be lost and changes nothing; with it the guest is put back.
func TestGoingBackToASnapshotNeedsConfirm(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := pvetest.UPID("pve1", "qmrollback", "100", "root@pam", time.Now().Unix())
	p.Answer("GET /nodes/pve1/qemu/100/snapshot", `[{"name":"before-upgrade","snaptime":1766300000},{"name":"current","parent":"before-upgrade","running":1}]`)
	p.Answer("GET /nodes/pve1/qemu/100/status/current", `{"status":"running","vmid":100}`)
	p.Answer("POST /nodes/pve1/qemu/100/snapshot/before-upgrade/rollback", `"`+upid+`"`)
	ended(p, upid, "qmrollback", "100")
	s := session(t, p, writes)

	asked := s.Call(t, "guest_snapshot_rollback", map[string]any{"guest": "web", "snapshot": "before-upgrade"})
	lost := acctest.Strs(t, asked["would_go"], "would_go")
	if !acctest.IsBool(asked["rolled_back"], false) || len(lost) != 2 || !strings.Contains(lost[0], "everything written to 100 (web) since 2025-12-21") || !strings.Contains(lost[1], "left stopped") || asked["note"] != "nothing changed: confirm goes back" {
		t.Errorf("going back without confirm = %v", asked)
	}
	if len(p.Requests("POST /nodes/pve1/qemu/100/snapshot/before-upgrade/rollback")) != 0 {
		t.Fatal("going back without confirm went back")
	}

	done := s.Call(t, "guest_snapshot_rollback", map[string]any{"guest": "web", "snapshot": "before-upgrade", "confirm": true})
	if !acctest.BoolOf(done["rolled_back"]) || done["would_go"] != nil || !acctest.BoolOf(acctest.Object(t, done["task"], "task")["ok"]) {
		t.Errorf("going back with confirm = %v", done)
	}
}

// Removing a snapshot without confirm says what would go and removes nothing; with it the snapshot is removed.
func TestRemovingASnapshotNeedsConfirm(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := pvetest.UPID("pve1", "vzdelsnapshot", "101", "root@pam", time.Now().Unix())
	p.Answer("GET /nodes/pve1/lxc/101/snapshot", `[{"name":"old","snaptime":1766300000},{"name":"current","parent":"old"}]`)
	p.Answer("DELETE /nodes/pve1/lxc/101/snapshot/old", `"`+upid+`"`)
	p.Then("DELETE /nodes/pve1/lxc/101/snapshot/old", func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/lxc/101/snapshot", `[{"name":"current"}]`)
		ended(p, upid, "vzdelsnapshot", "101")
	})
	s := session(t, p, writes)

	asked := s.Call(t, "guest_snapshot_delete", map[string]any{"guest": "db", "snapshot": "old"})
	if gone := acctest.Strs(t, asked["would_go"], "would_go"); !acctest.IsBool(asked["removed"], false) || len(gone) != 1 || !strings.Contains(gone[0], "the snapshot old of 101 (db), taken 2025-12-21") || len(p.Requests("DELETE /nodes/pve1/lxc/101/snapshot/old")) != 0 {
		t.Fatalf("removing without confirm = %v", asked)
	}

	done := s.Call(t, "guest_snapshot_delete", map[string]any{"guest": "db", "snapshot": "old", "confirm": true})
	if !acctest.BoolOf(done["removed"]) || done["would_go"] != nil || done["snapshots"] != nil {
		t.Errorf("removing with confirm = %v", done)
	}
}

// A dry run of a power change says what it would do to the guest as it is, and starts nothing.
func TestADryRunStartsNothing(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/lxc/101/status/current", `{"status":"stopped","vmid":101}`)
	got := session(t, p, writes).Call(t, "guest_start", map[string]any{"guest": "db", "dry_run": true})

	if !acctest.BoolOf(got["dry_run"]) || got["task"] != nil || !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"would start 101 (db) on pve1, which is stopped"}) || len(p.Requests("POST /nodes/pve1/lxc/101/status/start")) != 0 {
		t.Errorf("a dry run = %v", got)
	}
}

// A tool that checks what is there before it makes, removes or goes back to something changes nothing when that check cannot be read: a list PVE
// fails to give is not taken for one that lacks what was asked for.
func TestNothingIsChangedWhenWhatIsThereCannotBeRead(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		fixture func(*testing.T) *pvetest.Server
		read    string
		tool    string
		args    map[string]any
	}{
		{cluster, "GET /cluster/backup", "backup_job_create", map[string]any{"id": "nightly", "schedule": "02:00", "storage": "pbs1", "all": true}},
		{accessCluster, "GET /access/roles", "role_create", map[string]any{"role": "Watcher", "privileges": []any{"VM.Audit"}}},
		{accessCluster, "GET /access/domains", "realm_create", map[string]any{"realm": "corp2", "type": "ldap", "settings": map[string]any{"server1": "192.0.2.30", "base_dn": "dc=example,dc=net", "user_attr": "uid"}}},
		{accessCluster, "GET /access/users", "user_create", map[string]any{"user": "bob@pve"}},
		{cluster, "GET /cluster/metrics/server", "metric_server_create", map[string]any{"id": "graf", "type": "graphite", "server": "192.0.2.40", "port": 2003}},
		{cluster, "GET /cluster/notifications/targets", "notification_target_create", map[string]any{"name": "relay", "type": "sendmail", "settings": map[string]any{"mailto": "ops@example.net"}}},
		{cluster, "GET /cluster/notifications/matchers", "notification_matcher_create", map[string]any{"name": "errors", "targets": []any{"mail-to-root"}}},
		{cluster, "GET /nodes/pve1/qemu/100/snapshot", "guest_snapshot_create", map[string]any{"guest": "web", "snapshot": "before"}},
		{diskCluster, "GET /storage", "node_disk_storage_delete", map[string]any{"node": "pve1", "kind": "lvmthin", "name": "data", "confirm": true}},
		{cluster, "GET /nodes/pve1/qemu/100/status/current", "guest_snapshot_rollback", map[string]any{"guest": "web", "snapshot": "before-upgrade", "confirm": true}},
	} {
		p := c.fixture(t)
		p.Answer("GET /nodes/pve1/qemu/100/snapshot", `[{"name":"before-upgrade","snaptime":1766300000},{"name":"current","parent":"before-upgrade","running":1}]`)
		p.Fail(c.read, 500, "a made-up refusal to read")
		if msg := session(t, p, everything).CallErr(t, c.tool, c.args); !strings.Contains(msg, "a made-up refusal to read") {
			t.Errorf("%s with %s failing = %q", c.tool, c.read, msg)
		}
		if changes := slices.DeleteFunc(p.Calls(), func(call string) bool { return strings.HasPrefix(call, "GET ") }); len(changes) > 0 {
			t.Errorf("%s with %s failing went on to %v", c.tool, c.read, changes)
		}
	}
}

// Each of starting, shutting down, stopping and rebooting a guest is asked of PVE the way a virtual machine or a container takes it, and answers the
// guest's state once done; a stopped guest is not rebooted.
func TestEachGuestIsPoweredTheWayItsKindTakes(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		tool, guest, path, from, to string
	}{
		{"guest_start", "web", "qemu/100/status/start", "stopped", "running"},
		{"guest_start", "db", "lxc/101/status/start", "stopped", "running"},
		{"guest_shutdown", "web", "qemu/100/status/shutdown", "running", "stopped"},
		{"guest_shutdown", "db", "lxc/101/status/shutdown", "running", "stopped"},
		{"guest_stop", "web", "qemu/100/status/stop", "running", "stopped"},
		{"guest_stop", "db", "lxc/101/status/stop", "running", "stopped"},
		{"guest_reboot", "web", "qemu/100/status/reboot", "running", "running"},
		{"guest_reboot", "db", "lxc/101/status/reboot", "running", "running"},
	} {
		p := cluster(t)
		state := "GET /nodes/pve1/" + strings.Split(c.path, "/status/")[0] + "/status/current"
		upid := pvetest.UPID("pve1", "power", "", "root@pam!mcp", time.Now().Unix())
		p.Answer(state, `{"status":"`+c.from+`"}`)
		p.Answer("POST /nodes/pve1/"+c.path, `"`+upid+`"`)
		p.Then("POST /nodes/pve1/"+c.path, func(pvetest.Request) {
			ended(p, upid, "power", "")
			p.Answer(state, `{"status":"`+c.to+`"}`)
		})

		if got := session(t, p, writes).Call(t, c.tool, map[string]any{"guest": c.guest, "wait": 5}); got["status"] != c.to || len(p.Requests("POST /nodes/pve1/"+c.path)) != 1 {
			t.Errorf("%s of %s = %v", c.tool, c.guest, got)
		}
	}

	p := cluster(t)
	s := session(t, p, writes)
	if msg := s.CallErr(t, "guest_reboot", map[string]any{"guest": "db"}); !strings.Contains(msg, "guest 101 (db) is stopped, and only a running guest is rebooted: guest_start starts it") {
		t.Errorf("rebooting a stopped guest = %q", msg)
	}

	// PVE answering no task, and a task still going when the wait is over
	p.Answer("POST /nodes/pve1/lxc/101/status/start", `null`)
	if msg := s.CallErr(t, "guest_start", map[string]any{"guest": "db"}); !strings.Contains(msg, "guest 101 (db): the PVE did not say which task it started") {
		t.Errorf("no task = %q", msg)
	}
	upid := pvetest.UPID("pve1", "qmshutdown", "100", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /nodes/pve1/qemu/100/status/shutdown", `"`+upid+`"`)
	p.Answer("GET /nodes/pve1/tasks/"+upid+"/status", `{"upid":"`+upid+`","node":"pve1","status":"running","type":"qmshutdown","id":"100","user":"root@pam"}`)
	if got := s.Call(t, "guest_shutdown", map[string]any{"guest": "web", "wait": 1}); !strings.Contains(acctest.Str(got["note"]), "the task was still running when the wait was over") {
		t.Errorf("a task still going = %v", got)
	}
}

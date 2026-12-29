package tools

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
)

// server_info names the version, the cluster and how many of its nodes answer, what the token may do, and the node that does not answer.
func TestServerInfoSaysWhatThePVEIs(t *testing.T) {
	t.Parallel()

	got := session(t, cluster(t), Options{}).Call(t, "server_info", nil)

	if got["version"] != "9.3.1" || got["cluster"] != "lab" || !acctest.BoolOf(got["quorate"]) || acctest.Num(t, got["nodes"], "nodes") != 2 || acctest.Num(t, got["nodes_online"], "nodes_online") != 1 {
		t.Errorf("server_info = %v", got)
	}
	if privileges := acctest.Strs(t, got["privileges"], "privileges"); !slices.Equal(privileges, []string{"Datastore.Audit", "Sys.Audit", "VM.Audit", "VM.PowerMgmt"}) {
		t.Errorf("privileges = %v", privileges)
	}
	if note := acctest.Str(got["note"]); !strings.Contains(note, "1 of the cluster's 2 nodes do not answer") {
		t.Errorf("note = %q", note)
	}
}

// A token that may not see the cluster is told what it cannot see, rather than refused: the cluster's state is not asked for.
func TestServerInfoNamesWhatTheTokenCannotSee(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /access/permissions", `{"/":{"VM.Audit":1}}`)
	got := session(t, p, Options{}).Call(t, "server_info", nil)

	if note := acctest.Str(got["note"]); !strings.Contains(note, "lacks Sys.Audit, Datastore.Audit") {
		t.Errorf("note = %q", note)
	}
	if calls := p.Calls(); slices.Contains(calls, "GET /cluster/status") {
		t.Errorf("the cluster's state was asked for without Sys.Audit: %v", calls)
	}
}

// A PVE that refuses the token is an error that says so.
func TestServerInfoSaysWhenTheTokenIsRefused(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Unauthorized()
	msg := session(t, p, Options{}).CallErr(t, "server_info", nil)

	if !strings.Contains(msg, "could not be asked its version") || !strings.Contains(msg, "401") {
		t.Errorf("a refused token = %q", msg)
	}
}

// node_list and node_get read the nodes, whether they answer and how full they are.
func TestNodesAreListedAndDescribed(t *testing.T) {
	t.Parallel()

	s := session(t, cluster(t), Options{})

	rows := acctest.Rows(t, s.Call(t, "node_list", nil)["nodes"], "nodes")
	if len(rows) != 2 || rows[0]["node"] != "pve1" || !acctest.BoolOf(rows[0]["online"]) || !acctest.IsBool(rows[1]["online"], false) || acctest.Decimal(t, rows[0]["cpu_percent"], "cpu_percent") != 12.5 || acctest.Decimal(t, rows[0]["memory_percent"], "memory_percent") != 25 {
		t.Errorf("nodes = %v", rows)
	}
	// 16 GiB is past what a 32-bit number holds, so this fails on a 32-bit build if a size is read into one
	if got := acctest.Decimal(t, rows[0]["memory_bytes"], "memory_bytes"); got != 17179869184 {
		t.Errorf("pve1's memory = %.0f, want 16 GiB", got)
	}
	if rows[0]["subscription"] != "none" || rows[1]["subscription"] != "c" {
		t.Errorf("subscriptions = %v, %v", rows[0]["subscription"], rows[1]["subscription"])
	}

	got := s.Call(t, "node_get", map[string]any{"node": "pve1"})
	if got["cpu_model"] != "Made-up CPU" || acctest.Num(t, got["cores"], "cores") != 4 || got["boot_mode"] != "efi" || !acctest.IsBool(got["secure_boot"], false) || acctest.Decimal(t, got["root_percent"], "root_percent") != 95 {
		t.Errorf("node_get = %v", got)
	}
	if msg := s.CallErr(t, "node_get", map[string]any{"node": " "}); !strings.Contains(msg, "node is required") {
		t.Errorf("no node = %q", msg)
	}
}

// guest_list reads every guest from the cluster's one list, with a template's 1 read as yes, and filters it.
func TestGuestsAreListedAndFiltered(t *testing.T) {
	t.Parallel()

	s := session(t, cluster(t), Options{})

	ids := func(args map[string]any) []int {
		rows := acctest.Rows(t, s.Call(t, "guest_list", args)["guests"], "guests")
		out := make([]int, 0, len(rows))
		for _, row := range rows {
			out = append(out, acctest.NumOr0(row["vmid"]))
		}

		return out
	}
	if got := ids(nil); !slices.Equal(got, []int{100, 101, 102, 900}) {
		t.Errorf("every guest = %v", got)
	}
	for _, c := range []struct {
		args map[string]any
		want []int
	}{
		{map[string]any{"tag": "frontend"}, []int{100}},
		{map[string]any{"pool": "lab"}, []int{101}},
		{map[string]any{"type": "lxc"}, []int{101}},
		{map[string]any{"node": "pve2"}, []int{102}},
		{map[string]any{"status": "stopped"}, []int{101, 900}},
		{map[string]any{"name": "TEMPLATE"}, []int{900}},
	} {
		if got := ids(c.args); !slices.Equal(got, c.want) {
			t.Errorf("guest_list %v = %v, want %v", c.args, got, c.want)
		}
	}

	rows := acctest.Rows(t, s.Call(t, "guest_list", map[string]any{"name": "web"})["guests"], "guests")
	if len(rows) != 1 || !acctest.IsBool(rows[0]["template"], false) || !slices.Equal(acctest.Strs(t, rows[0]["tags"], "tags"), []string{"frontend", "prod"}) {
		t.Errorf("web = %v", rows)
	}
	if rows = acctest.Rows(t, s.Call(t, "guest_list", map[string]any{"name": "base"})["guests"], "guests"); len(rows) != 1 || !acctest.BoolOf(rows[0]["template"]) {
		t.Errorf("the template = %v", rows)
	}
	if msg := s.CallErr(t, "guest_list", map[string]any{"type": "vm"}); !strings.Contains(msg, "want qemu or lxc") {
		t.Errorf("a bad type = %q", msg)
	}
}

// guest_get finds a guest by id or name, and gives its whole configuration, numbered disks and network cards included.
func TestAGuestIsDescribedWithItsWholeConfiguration(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/qemu/100/config", `{"name":"web","memory":"1024","cores":2,"onboot":1,"protection":0,"ostype":"l26","scsi0":"local-lvm:vm-100-disk-0,size=10G","net0":"virtio=BC:24:11:00:00:01,bridge=vmbr0","net1":"virtio=BC:24:11:00:00:02,bridge=vmbr1","digest":"x"}`)
	p.Answer("GET /nodes/pve1/qemu/100/status/current", `{"status":"running","agent":1,"vmid":100}`)
	s := session(t, p, Options{})

	got := s.Call(t, "guest_get", map[string]any{"guest": "web"})
	config := acctest.Object(t, got["config"], "config")
	if acctest.Num(t, got["vmid"], "vmid") != 100 || !acctest.BoolOf(got["on_boot"]) || !acctest.IsBool(got["protected"], false) || !acctest.BoolOf(got["agent"]) || got["os_type"] != "l26" {
		t.Errorf("guest_get = %v", got)
	}
	if config["net1"] != "virtio=BC:24:11:00:00:02,bridge=vmbr1" || config["scsi0"] == nil || config["cores"] != "2" || config["onboot"] != "1" {
		t.Errorf("config = %v", config)
	}

	if msg := s.CallErr(t, "guest_get", map[string]any{"guest": "nothing"}); !strings.Contains(msg, `no guest in the cluster has the id or name "nothing"`) {
		t.Errorf("no such guest = %q", msg)
	}
}

// Two guests of one name are refused by name, naming both ids.
func TestAGuestNamedTwiceIsAskedForByID(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.AnswerWhen("GET /cluster/resources", "type", "vm", `[{"vmid":100,"name":"twin","type":"qemu","node":"pve1"},{"vmid":101,"name":"Twin","type":"lxc","node":"pve1"}]`)
	msg := session(t, p, Options{}).CallErr(t, "guest_get", map[string]any{"guest": "twin"})

	if !strings.Contains(msg, `2 guests are named "twin" (100, 101)`) {
		t.Errorf("a name two guests share = %q", msg)
	}
}

// storage_list joins each storage's setup to how full it is on each node, names a Proxmox Backup Server's datastore, and reads a disabled one.
func TestStoragesAreListedWithWhereTheyAreAndHowFull(t *testing.T) {
	t.Parallel()

	s := session(t, cluster(t), Options{})

	rows := acctest.Rows(t, s.Call(t, "storage_list", nil)["storages"], "storages")
	byName := map[string]map[string]any{}
	for _, row := range rows {
		byName[acctest.Str(row["storage"])] = row
	}
	pbs := byName["pbs1"]
	if pbs["server"] != "192.0.2.10" || pbs["datastore"] != "store1" || pbs["namespace"] != "pve" || pbs["fingerprint"] != pbsFingerprint || acctest.Num(t, pbs["port"], "port") != 8007 || !acctest.BoolOf(pbs["shared"]) || pbs["keep"] != "keep-daily=7" {
		t.Errorf("pbs1 = %v", pbs)
	}
	if local := byName["local"]; local["path"] != "/var/lib/vz" || !acctest.IsBool(local["shared"], false) || len(acctest.Rows(t, local["usage"], "usage")) != 2 || !slices.Equal(acctest.Strs(t, local["content"], "content"), []string{"backup", "iso", "vztmpl"}) {
		t.Errorf("local = %v", local)
	}
	if nfs := byName["old-nfs"]; !acctest.IsBool(nfs["enabled"], false) || len(acctest.Rows(t, nfs["usage"], "usage")) != 0 {
		t.Errorf("old-nfs = %v", nfs)
	}

	if rows = acctest.Rows(t, s.Call(t, "storage_list", map[string]any{"type": "pbs"})["storages"], "storages"); len(rows) != 1 {
		t.Errorf("only pbs = %v", rows)
	}
	if rows = acctest.Rows(t, s.Call(t, "storage_list", map[string]any{"content": "backup"})["storages"], "storages"); len(rows) != 3 {
		t.Errorf("only those that hold backups = %v", rows)
	}
}

// storage_content reads a storage from each node that reaches it, newest first.
func TestAStoragesContentIsListedNewestFirst(t *testing.T) {
	t.Parallel()

	s := session(t, cluster(t), Options{})

	rows := acctest.Rows(t, s.Call(t, "storage_content", map[string]any{"storage": "local"})["items"], "items")
	if len(rows) != 2 || rows[0]["content"] != "backup" || rows[0]["node"] != "pve1" || rows[1]["volid"] != "local:iso/installer.iso" {
		t.Errorf("local = %v", rows)
	}
	if msg := s.CallErr(t, "storage_content", map[string]any{"storage": "nope"}); !strings.Contains(msg, `there is no storage "nope": there are local, local-lvm, old-nfs, pbs1`) {
		t.Errorf("no such storage = %q", msg)
	}
}

// A storage just added, which the cluster has yet to list on any node, is read from a node that says it reaches it.
func TestAStorageJustAddedIsReadFromANodeThatReachesIt(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /storage", `[{"storage":"fresh","type":"dir","path":"/srv/fresh","content":"iso","nodes":"pve1","digest":"d1"}]`)
	p.Answer("GET /nodes/pve1/storage/fresh/status", `{"type":"dir","content":"iso","active":1,"enabled":1,"total":100,"used":1,"avail":99}`)
	p.Answer("GET /nodes/pve1/storage/fresh/content", `[{"volid":"fresh:iso/new.iso","content":"iso","size":1000,"format":"iso"}]`)

	rows := acctest.Rows(t, session(t, p, Options{}).Call(t, "storage_content", map[string]any{"storage": "fresh"})["items"], "items")
	if len(rows) != 1 || rows[0]["volid"] != "fresh:iso/new.iso" || len(p.Requests("GET /nodes/pve2/storage/fresh/status")) != 0 {
		t.Errorf("fresh = %v", rows)
	}
}

// guest_backups names the jobs that take a guest and its backups on every storage, as Proxmox Backup Server names them, with how each was checked.
func TestAGuestsBackupsAreNamedAsTheBackupServerNamesThem(t *testing.T) {
	t.Parallel()

	s := session(t, cluster(t), Options{})

	got := s.Call(t, "guest_backups", map[string]any{"guest": "100"})
	if got["backup_type"] != "vm" || got["backup_id"] != "100" || got["note"] != nil {
		t.Errorf("guest_backups = %v", got)
	}
	jobs := acctest.Rows(t, got["jobs"], "jobs")
	if exclude := acctest.RowsOfAny(jobs[0]["exclude"]); len(jobs) != 1 || jobs[0]["id"] != "nightly" || jobs[0]["keep"] != "keep-last=3" || len(exclude) != 1 || acctest.NumOr0(exclude[0]) != 900 {
		t.Errorf("jobs = %v", jobs)
	}
	backups := acctest.Rows(t, got["backups"], "backups")
	if len(backups) != 2 || backups[0]["backup_time"] != got["newest"] || backups[0]["datastore"] != "store1" || backups[0]["namespace"] != "pve" || backups[0]["server"] != "192.0.2.10" || backups[0]["verified"] != "ok" {
		t.Errorf("backups = %v", backups)
	}
	if !acctest.BoolOf(backups[1]["protected"]) || backups[1]["verified"] != "failed" || backups[1]["backup_type"] != "vm" {
		t.Errorf("the older backup = %v", backups[1])
	}

	// the container is taken by both jobs, the pool's disabled, and has one backup, taken by hand, in a file on a storage that is not shared
	got = s.Call(t, "guest_backups", map[string]any{"guest": "db"})
	backups = acctest.Rows(t, got["backups"], "backups")
	if got["backup_type"] != "ct" || len(acctest.Rows(t, got["jobs"], "jobs")) != 2 || len(backups) != 1 || backups[0]["backup_type"] != "ct" || backups[0]["node"] != "pve1" || backups[0]["notes"] != "db, by hand" {
		t.Errorf("db's backups = %v", got)
	}

	// the template is left out of the nightly job and is in no pool
	got = s.Call(t, "guest_backups", map[string]any{"guest": "900"})
	if note := acctest.Str(got["note"]); len(acctest.Rows(t, got["jobs"], "jobs")) != 0 || !strings.Contains(note, "no enabled backup job takes this guest, and it has no backup") {
		t.Errorf("the template's backups = %v", got)
	}
}

// backup_job_list reads the jobs, 1 and 0 as yes and no, and backup_job_get names the guests a job takes as the cluster stands, with their disks.
func TestBackupJobsAreListedWithTheGuestsTheyTake(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/backup/nightly/included_volumes", `{"children":[{"id":100,"name":"web","type":"qemu","leaf":0,"children":[{"id":"100:scsi0","name":"local-lvm:vm-100-disk-0","included":1,"reason":"enabled","leaf":1},
		{"id":"100:scsi1","name":"local-lvm:vm-100-disk-1","included":0,"reason":"disabled","leaf":1}]}]}`)
	s := session(t, p, Options{})

	jobs := acctest.Rows(t, s.Call(t, "backup_job_list", nil)["jobs"], "jobs")
	if len(jobs) != 2 || jobs[0]["id"] != "lab-weekly" || !acctest.IsBool(jobs[0]["enabled"], false) || jobs[0]["selection"] != "pool" || !acctest.BoolOf(jobs[1]["enabled"]) || jobs[1]["selection"] != "all" || jobs[1]["next_run"] == nil {
		t.Errorf("jobs = %v", jobs)
	}

	got := s.Call(t, "backup_job_get", map[string]any{"id": "nightly"})
	guests := acctest.Rows(t, got["guests"], "guests")
	ids := make([]int, 0, len(guests))
	for _, g := range guests {
		ids = append(ids, acctest.NumOr0(g["vmid"]))
	}
	if !slices.Equal(ids, []int{100, 101, 102}) {
		t.Errorf("nightly takes %v, want every guest but the template it leaves out", ids)
	}
	if disks := acctest.Rows(t, guests[0]["disks"], "disks"); len(disks) != 2 || disks[0]["disk"] != "scsi0" || !acctest.BoolOf(disks[0]["included"]) || disks[1]["reason"] != "disabled" || len(acctest.Rows(t, guests[1]["disks"], "disks")) != 0 {
		t.Errorf("web's disks = %v", guests[0])
	}
	if msg := s.CallErr(t, "backup_job_get", map[string]any{"id": "nope"}); !strings.Contains(msg, `there is no backup job "nope": there are lab-weekly, nightly`) {
		t.Errorf("no such job = %q", msg)
	}
}

// task_list asks every node that answers, reads who started each task and when from its id, and says which ended well.
func TestTasksAreListedNewestFirstFromEveryNodeThatAnswers(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	withTasks(p)
	s := session(t, p, Options{})

	rows := acctest.Rows(t, s.Call(t, "task_list", nil)["tasks"], "tasks")
	if len(rows) != 4 {
		t.Fatalf("tasks = %v", rows)
	}
	failed, done, warned, running := rows[0], rows[1], rows[2], rows[3]
	if failed["type"] != "vzdump" || !acctest.IsBool(failed["ok"], false) || failed["status"] != "job errors" || failed["user"] != "root@pam" || failed["node"] != "pve1" {
		t.Errorf("the failed backup = %v", failed)
	}
	if !acctest.BoolOf(done["ok"]) || done["worker_id"] != "100" || acctest.Num(t, done["duration_seconds"], "duration_seconds") != 60 {
		t.Errorf("the backup that went well = %v", done)
	}
	if !acctest.BoolOf(warned["ok"]) || !acctest.BoolOf(warned["warnings"]) {
		t.Errorf("the start with a warning = %v", warned)
	}
	if running["status"] != "running" || running["ended"] != nil || acctest.Num(t, running["duration_seconds"], "duration_seconds") < 20*3600 {
		t.Errorf("the running task = %v", running)
	}

	if rows = acctest.Rows(t, s.Call(t, "task_list", map[string]any{"running": true})["tasks"], "tasks"); len(rows) != 1 {
		t.Errorf("running = %v", rows)
	}
	if calls := p.Calls(); slices.Contains(calls, "GET /nodes/pve2/tasks") {
		t.Errorf("the node that does not answer was asked: %v", calls)
	}
	asked := p.Last("GET /nodes/pve1/tasks")
	if asked.Query.Get("source") != "all" || asked.Query.Get("since") == "" {
		t.Errorf("the list was asked for as %v", asked.Query)
	}

	s.Call(t, "task_list", map[string]any{"failed": true, "type": "vzdump", "vmid": 100})
	asked = p.Last("GET /nodes/pve1/tasks")
	if asked.Query.Get("errors") != "1" && asked.Query.Get("errors") != "true" || asked.Query.Get("typefilter") != "vzdump" || asked.Query.Get("vmid") != "100" {
		t.Errorf("the failed backups of 100 were asked for as %v", asked.Query)
	}
	if msg := s.CallErr(t, "task_list", map[string]any{"since": "yesterday"}); !strings.Contains(msg, "RFC 3339") {
		t.Errorf("a bad since = %q", msg)
	}
}

// task_log reads every line of a task's log, or its last few, which is where a failure is said.
func TestATasksLogIsReadToTheEnd(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := "UPID:pve1:00001234:00005678:676A0000:vzdump::root@pam:"
	p.Answer("GET /nodes/pve1/tasks/"+upid+"/log", `[{"n":1,"t":"INFO: starting new backup job"},{"n":2,"t":"ERROR: Backup of VM 101 failed - no space left"},{"n":3,"t":"TASK ERROR: job errors"}]`)
	s := session(t, p, Options{})

	if lines := acctest.Strs(t, s.Call(t, "task_log", map[string]any{"upid": upid, "tail": 2})["lines"], "lines"); len(lines) != 2 || lines[1] != "TASK ERROR: job errors" {
		t.Errorf("the last two lines = %v", lines)
	}
	got := s.Call(t, "task_log", map[string]any{"upid": upid})
	if lines := acctest.Strs(t, got["lines"], "lines"); len(lines) != 3 || acctest.Num(t, got["total"], "total") != 3 {
		t.Errorf("every line = %v", got)
	}
	if msg := s.CallErr(t, "task_log", map[string]any{"upid": "UPID:pbs:0000:0000:0000:0000:garbage::root@pam:"}); !strings.Contains(msg, "is not a PVE task id") {
		t.Errorf("a PBS task id = %q", msg)
	}
}

// A long log is read a line at a time and only the lines asked for are kept: a page from the middle, and the last few, each where it sits in the whole.
func TestALongTasksLogKeepsOnlyThePageAskedFor(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := "UPID:pve1:00001234:00005678:676A0000:vzdump::root@pam:"
	lines := make([]string, 0, 25)
	for n := 1; n <= 25; n++ {
		lines = append(lines, fmt.Sprintf(`{"n":%d,"t":"line %d"}`, n, n))
	}
	p.Answer("GET /nodes/pve1/tasks/"+upid+"/log", "["+strings.Join(lines, ",")+"]")
	s := session(t, p, Options{})

	for _, c := range []struct {
		args        map[string]any
		first, last string
		offset      int
	}{
		{map[string]any{"offset": 10, "limit": 5}, "line 11", "line 15", 10},
		{map[string]any{"offset": 22, "limit": 5}, "line 23", "line 25", 22},
		{map[string]any{"tail": 4}, "line 22", "line 25", 21},
		{map[string]any{"tail": 30}, "line 1", "line 25", 0},
	} {
		c.args["upid"] = upid
		got := s.Call(t, "task_log", c.args)
		read := acctest.Strs(t, got["lines"], "lines")
		if len(read) == 0 || read[0] != c.first || read[len(read)-1] != c.last || acctest.Num(t, got["total"], "total") != 25 || acctest.Num(t, got["offset"], "offset") != c.offset {
			t.Errorf("task_log %v = %v", c.args, got)
		}
	}
	if got := s.Call(t, "task_log", map[string]any{"upid": upid, "offset": 40}); len(acctest.Strs(t, got["lines"], "lines")) != 0 || acctest.Num(t, got["total"], "total") != 25 {
		t.Errorf("a page past the end = %v", got)
	}
}

// A call the PVE refuses says what it said, from its own words.
func TestWhatThePVESaidIsPassedOn(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Fail("GET /nodes/pve1/status", http.StatusInternalServerError, "hostname lookup 'pve1' failed")
	msg := session(t, p, Options{}).CallErr(t, "node_get", map[string]any{"node": "pve1"})

	if !strings.Contains(msg, "hostname lookup 'pve1' failed") {
		t.Errorf("a refusal = %q", msg)
	}
}

// A storage just added, that no node has reported on yet, is looked in all the same, as a backup is often taken to one at once.
func TestABackupIsFoundOnAStorageNotReportedYet(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.AnswerWhen("GET /cluster/resources", "type", "storage", `[{"id":"storage/pve1/local","type":"storage","storage":"local","node":"pve1","status":"available","disk":50,"maxdisk":100,"plugintype":"dir","content":"iso,vztmpl,backup","shared":0}]`)
	p.Answer("GET /nodes/pve1/storage/pbs1/status", `{"type":"pbs","content":"backup","active":1,"enabled":1,"shared":1}`)
	s := session(t, p, Options{})

	got := s.Call(t, "guest_backups", map[string]any{"guest": "100"})
	on := slices.DeleteFunc(acctest.Rows(t, got["backups"], "backups"), func(b map[string]any) bool { return b["storage"] != "pbs1" })
	if len(on) != 2 || len(p.Requests("GET /nodes/pve1/storage/pbs1/content")) != 1 {
		t.Errorf("the backups on pbs1 = %v", on)
	}
}

// A node PVE cannot reach just then, as while its API restarts, is left out of a read of many nodes, which says so.
func TestANodePVECannotReachIsLeftOutOfAReadOfMany(t *testing.T) {
	t.Parallel()

	p := bothOnline(t)
	p.AnswerWhen("GET /cluster/resources", "type", "storage", `[
		{"id":"storage/pve1/local","type":"storage","storage":"local","node":"pve1","status":"available","disk":50,"maxdisk":100,"plugintype":"dir","content":"iso,vztmpl,backup","shared":0},
		{"id":"storage/pve2/local","type":"storage","storage":"local","node":"pve2","status":"available","disk":50,"maxdisk":100,"plugintype":"dir","content":"iso,vztmpl,backup","shared":0},
		{"id":"storage/pve1/pbs1","type":"storage","storage":"pbs1","node":"pve1","status":"available","disk":10,"maxdisk":100,"plugintype":"pbs","shared":1}]`)
	p.Fail("GET /nodes/pve2/storage/local/content", 596, "Connection refused")
	s := session(t, p, Options{})

	got := s.Call(t, "storage_content", map[string]any{"storage": "local"})
	if !strings.Contains(acctest.Str(got["note"]), "PVE could not reach pve2 just then") || len(acctest.Rows(t, got["items"], "items")) != 2 {
		t.Errorf("storage_content = %v", got)
	}
	if backups := s.Call(t, "guest_backups", map[string]any{"guest": "101"}); !strings.Contains(acctest.Str(backups["note"]), "PVE could not reach pve2 just then") {
		t.Errorf("guest_backups = %v", backups)
	}
	if msg := s.CallErr(t, "storage_content", map[string]any{"storage": "local", "node": "pve2"}); !strings.Contains(msg, "596") {
		t.Errorf("reading only the node PVE cannot reach = %q", msg)
	}

	p.Answer("GET /nodes", `[{"node":"pve1","status":"online"},{"node":"pve2","status":"online"}]`)
	p.Answer("GET /nodes/pve1/tasks", `[]`)
	p.Fail("GET /nodes/pve2/tasks", 596, "Connection refused")
	if tasks := s.Call(t, "task_list", nil); !strings.Contains(acctest.Str(tasks["note"]), "PVE could not reach pve2 just then") {
		t.Errorf("task_list = %v", tasks)
	}
	if msg := s.CallErr(t, "task_list", map[string]any{"node": "pve2"}); !strings.Contains(msg, "596") {
		t.Errorf("listing only the tasks of the node PVE cannot reach = %q", msg)
	}
	found := acctest.Rows(t, s.Call(t, "audit_tasks", nil)["findings"], "findings")
	if !slices.ContainsFunc(found, func(f map[string]any) bool { return f["check"] == "tasks_unread" && f["node"] == "pve2" }) {
		t.Errorf("audit_tasks = %v", found)
	}
}

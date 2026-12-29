package tools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// madeBy has a call start a task that ends OK, after which the cluster lists one more guest, as a node does once it has made one.
func madeBy(p *pvetest.Server, call, upid, kind, id, guest string) {
	p.Answer(call, `"`+upid+`"`)
	p.Then(call, func(pvetest.Request) {
		p.AnswerWhen("GET /cluster/resources", "type", "vm", "["+clusterGuests+","+guest+"]")
		ended(p, upid, kind, id)
	})
}

// sentAs is what a request sent of each setting named, as JSON.
func sentAs(r pvetest.Request, names ...string) map[string]string {
	out := map[string]string{}
	for _, n := range names {
		out[n] = r.Sent(n)
	}

	return out
}

// guest_create makes a container by PVE's own names for its settings, a setting of 0 among them, follows the task, and answers the guest listed.
func TestAContainerIsMadeFromATemplate(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/nextid", `"105"`)
	upid := pvetest.UPID("pve1", "vzcreate", "105", "root@pam!mcp", time.Now().Unix())
	madeBy(p, "POST /nodes/pve1/lxc", upid, "vzcreate", "105", `{"id":"lxc/105","type":"lxc","vmid":105,"name":"cache","node":"pve1","status":"stopped","template":0}`)
	s := session(t, p, writes)
	args := map[string]any{"type": "lxc", "name": "cache", "template": "local:vztmpl/alpine-3.21-default_20241217_amd64.tar.xz", "disk": "local-lvm:2", "bridge": "vmbr0", "memory_mb": 128, "settings": map[string]any{"swap": "0"}, "dry_run": true}

	dry := s.Call(t, "guest_create", args)
	if said := strings.Join(acctest.Strs(t, dry["changes"], "changes"), " "); !strings.Contains(said, "would make the container 105 (cache) on pve1 with") || !strings.Contains(said, "swap=0") || !strings.Contains(said, "unprivileged=1") || len(p.Requests("POST /nodes/pve1/lxc")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}

	delete(args, "dry_run")
	got := s.Call(t, "guest_create", args)
	sent := sentAs(p.Last("POST /nodes/pve1/lxc"), "vmid", "hostname", "ostemplate", "rootfs", "net0", "swap", "memory", "unprivileged")
	want := map[string]string{"vmid": `"105"`, "hostname": `"cache"`, "ostemplate": `"local:vztmpl/alpine-3.21-default_20241217_amd64.tar.xz"`, "rootfs": `"local-lvm:2"`, "net0": `"name=eth0,bridge=vmbr0,ip=dhcp"`, "swap": `"0"`, "memory": `"128"`, "unprivileged": `"1"`}
	for k, v := range want {
		if sent[k] != v {
			t.Errorf("sent %s = %s, want %s", k, sent[k], v)
		}
	}
	if guest := acctest.Object(t, got["guest"], "guest"); acctest.Num(t, guest["vmid"], "vmid") != 105 || acctest.Object(t, got["task"], "task")["upid"] != upid {
		t.Errorf("guest_create = %v", got)
	}
}

// A guest is not made twice: an id taken is refused, a name taken is refused without an id, and the guest asked for already there is left alone.
func TestAGuestIsNotMadeTwice(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	s := session(t, p, writes)

	if msg := s.CallErr(t, "guest_create", map[string]any{"type": "qemu", "name": "other", "vmid": 100}); !strings.Contains(msg, "the id 100 is taken by the virtual machine web on pve1") {
		t.Errorf("an id taken = %q", msg)
	}
	if msg := s.CallErr(t, "guest_create", map[string]any{"type": "qemu", "name": "web"}); !strings.Contains(msg, "a guest is already named web (100 on pve1): give vmid to make another of that name anyway") {
		t.Errorf("a name taken = %q", msg)
	}
	got := s.Call(t, "guest_create", map[string]any{"type": "lxc", "name": "db", "vmid": 101, "template": "local:vztmpl/x.tar.zst", "disk": "local-lvm:1"})
	if !strings.Contains(acctest.Str(got["note"]), "nothing needed doing: the container 101 (db) is already there") {
		t.Errorf("a guest already made = %v", got)
	}
	if msg := s.CallErr(t, "guest_create", map[string]any{"type": "qemu", "name": "x", "settings": map[string]any{"cipassword": "hunter2"}}); !strings.Contains(msg, "settings holds cipassword, a secret: put it in a file") || strings.Contains(msg, "hunter2") {
		t.Errorf("a password in settings = %q", msg)
	}
	if msg := s.CallErr(t, "guest_create", map[string]any{"type": "lxc", "name": "x", "disk": "local-lvm:1"}); !strings.Contains(msg, "template is required for a container") {
		t.Errorf("a container with no template = %q", msg)
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return strings.HasPrefix(c, "POST ") }) {
		t.Errorf("a refused guest was made: %v", p.Calls())
	}
}

// A password is read from a file, sent as cloud-init's for a virtual machine, and never answered.
func TestAPasswordIsReadFromAFileAndNeverAnswered(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(file, []byte("correct horse\n"), 0o644); err != nil { //nolint:gosec // G306: open to others on purpose, to be noted
		t.Fatal(err)
	}
	p := cluster(t)
	p.Answer("GET /cluster/nextid", `106`)
	madeBy(p, "POST /nodes/pve1/qemu", pvetest.UPID("pve1", "qmcreate", "106", "root@pam!mcp", time.Now().Unix()), "qmcreate", "106", `{"id":"qemu/106","type":"qemu","vmid":106,"name":"app","node":"pve1","status":"stopped","template":0}`)
	s := session(t, p, writes)

	dry := s.Call(t, "guest_create", map[string]any{"type": "qemu", "name": "app", "disk": "local-lvm:4", "password_file": file, "dry_run": true})
	got := s.Call(t, "guest_create", map[string]any{"type": "qemu", "name": "app", "disk": "local-lvm:4", "password_file": file})

	sent := sentAs(p.Last("POST /nodes/pve1/qemu"), "cipassword", "scsi0", "scsihw", "name")
	if sent["cipassword"] != `"correct horse"` || sent["scsi0"] != `"local-lvm:4"` || sent["scsihw"] != `"virtio-scsi-single"` || sent["name"] != `"app"` {
		t.Errorf("sent %v", sent)
	}
	for _, answer := range []map[string]any{dry, got} {
		said, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(said), "correct horse") || !strings.Contains(string(said), "chmod 600") {
			t.Errorf("the answer = %s", said)
		}
	}
	if !strings.Contains(strings.Join(acctest.Strs(t, dry["changes"], "changes"), " "), "cipassword=(from its file)") {
		t.Errorf("a dry run = %v", dry)
	}
}

// guest_clone copies a template linked on its own node unless told otherwise, and answers the copy.
func TestATemplateIsCopied(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/nextid", `"107"`)
	madeBy(p, "POST /nodes/pve1/qemu/900/clone", pvetest.UPID("pve1", "qmclone", "900", "root@pam!mcp", time.Now().Unix()), "qmclone", "900", `{"id":"qemu/107","type":"qemu","vmid":107,"name":"web2","node":"pve1","status":"stopped","template":0}`)
	got := session(t, p, writes).Call(t, "guest_clone", map[string]any{"guest": "base-template", "name": "web2", "node": "pve1"})

	sent := sentAs(p.Last("POST /nodes/pve1/qemu/900/clone"), "newid", "name", "target", "full")
	if sent["newid"] != "107" || sent["name"] != `"web2"` || sent["target"] != "" || sent["full"] != "" {
		t.Errorf("sent %v", sent)
	}
	if !slices.Contains(acctest.Strs(t, got["changes"], "changes"), "made a copy 107 (web2) of 900 (base-template) on pve1") || acctest.Num(t, acctest.Object(t, got["guest"], "guest")["vmid"], "vmid") != 107 {
		t.Errorf("guest_clone = %v", got)
	}
}

// guest_config_set sends only what changes, with the settings it read's digest, says each change with what it was, and what waits for a restart.
func TestAGuestsSettingsAreChangedAndWhatWaitsIsSaid(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/qemu/100/config", `{"name":"web","memory":"1024","cores":2,"net0":"virtio=BC:24:11:00:00:01,bridge=vmbr0","digest":"abc123"}`)
	p.Answer("PUT /nodes/pve1/qemu/100/config", `null`)
	p.Answer("GET /nodes/pve1/qemu/100/pending", `[{"key":"memory","value":1024,"pending":2048},{"key":"cores","value":2},{"key":"net0","value":"virtio=BC:24:11:00:00:01,bridge=vmbr0","delete":1}]`)
	s := session(t, p, writes)

	got := s.Call(t, "guest_config_set", map[string]any{"guest": "web", "settings": map[string]any{"memory": "2048", "cores": "2"}, "remove": []any{"net0", "net1"}})
	sent := sentAs(p.Last("PUT /nodes/pve1/qemu/100/config"), "memory", "cores", "delete", "digest")
	if sent["memory"] != `"2048"` || sent["cores"] != "" || sent["delete"] != `"net0"` || sent["digest"] != `"abc123"` {
		t.Errorf("sent %v", sent)
	}
	if changes := acctest.Strs(t, got["changes"], "changes"); !slices.Equal(changes, []string{"set memory from 1024 to 2048", "took away net0, which was virtio=BC:24:11:00:00:01,bridge=vmbr0"}) {
		t.Errorf("changes = %v", changes)
	}
	pending := acctest.Rows(t, got["pending"], "pending")
	if len(pending) != 2 || pending[0]["setting"] != "memory" || pending[0]["now"] != "1024" || pending[0]["after"] != "2048" || pending[1]["setting"] != "net0" || !acctest.BoolOf(pending[1]["removed"]) {
		t.Errorf("pending = %v", pending)
	}
	if _, digest := acctest.Object(t, got["config"], "config")["digest"]; digest {
		t.Errorf("the config answered holds its digest: %v", got["config"])
	}

	before := len(p.Requests("PUT /nodes/pve1/qemu/100/config"))
	again := s.Call(t, "guest_config_set", map[string]any{"guest": "web", "settings": map[string]any{"cores": "2"}})
	if !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") || len(p.Requests("PUT /nodes/pve1/qemu/100/config")) != before {
		t.Errorf("settings already as asked = %v", again)
	}
}

// A stopped guest is made a template, a running one is refused, and a template is left as it is.
func TestAStoppedGuestIsMadeATemplate(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("POST /nodes/pve1/lxc/101/template", `null`)
	p.Then("POST /nodes/pve1/lxc/101/template", func(pvetest.Request) {
		p.AnswerWhen("GET /cluster/resources", "type", "vm", `[{"id":"lxc/101","type":"lxc","vmid":101,"name":"db","node":"pve1","status":"stopped","template":1}]`)
	})
	s := session(t, p, writes)

	if msg := s.CallErr(t, "guest_template_convert", map[string]any{"guest": "web"}); !strings.Contains(msg, "guest 100 (web) is running, and only a stopped guest is made a template") {
		t.Errorf("a running guest = %q", msg)
	}
	if got := s.Call(t, "guest_template_convert", map[string]any{"guest": "900"}); !strings.Contains(acctest.Str(got["note"]), "is already a template") {
		t.Errorf("a template = %v", got)
	}
	got := s.Call(t, "guest_template_convert", map[string]any{"guest": "db"})
	if !slices.Contains(acctest.Strs(t, got["changes"], "changes"), "made 101 (db) a template") || !acctest.BoolOf(acctest.Object(t, got["guest"], "guest")["template"]) {
		t.Errorf("guest_template_convert = %v", got)
	}
}

// guest_delete says what would go, its disks and the job that names it, removes nothing without confirm, and refuses a running or protected guest.
func TestAGuestIsRemovedOnlyWhenStoppedAndConfirmed(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/backup", `[{"id":"db-only","type":"vzdump","enabled":1,"schedule":"02:00","storage":"local","vmid":"101,102"}]`)
	p.Answer("GET /nodes/pve1/lxc/101/config", `{"hostname":"db","rootfs":"local-lvm:vm-101-disk-0,size=1G","mp0":"local-lvm:vm-101-disk-1,mp=/data,size=2G","digest":"d"}`)
	p.Answer("GET /nodes/pve1/lxc/101/snapshot", `[{"name":"before","snaptime":1700000000},{"name":"current","running":0}]`)
	upid := pvetest.UPID("pve1", "vzdestroy", "101", "root@pam!mcp", time.Now().Unix())
	p.Answer("DELETE /nodes/pve1/lxc/101", `"`+upid+`"`)
	p.Then("DELETE /nodes/pve1/lxc/101", func(pvetest.Request) { ended(p, upid, "vzdestroy", "101") })
	s := session(t, p, writes)

	if msg := s.CallErr(t, "guest_delete", map[string]any{"guest": "web", "confirm": true}); !strings.Contains(msg, "guest 100 (web) is running, and only a stopped guest is removed") {
		t.Errorf("a running guest = %q", msg)
	}
	asked := s.Call(t, "guest_delete", map[string]any{"guest": "db"})
	wouldGo := strings.Join(acctest.Strs(t, asked["would_go"], "would_go"), "; ")
	for _, want := range []string{"the container 101 (db) and its settings", "its disk mp0, local-lvm:vm-101-disk-1", "its disk rootfs, local-lvm:vm-101-disk-0", "its 1 snapshots"} {
		if !strings.Contains(wouldGo, want) {
			t.Errorf("would go = %q, want %q in it", wouldGo, want)
		}
	}
	if note := acctest.Str(asked["note"]); !strings.Contains(note, "the backup job db-only names it") || !strings.Contains(note, "nothing was removed") || acctest.BoolOf(asked["removed"]) || len(p.Requests("DELETE /nodes/pve1/lxc/101")) != 0 {
		t.Errorf("without confirm = %v", asked)
	}

	got := s.Call(t, "guest_delete", map[string]any{"guest": "db", "purge": true, "confirm": true})
	if q := p.Last("DELETE /nodes/pve1/lxc/101").Query; q.Get("purge") != "1" || !acctest.BoolOf(got["removed"]) || got["would_go"] != nil {
		t.Errorf("guest_delete = %v, query %v", got, q)
	}

	p.Answer("GET /nodes/pve1/lxc/101/config", `{"hostname":"db","protection":1,"digest":"d"}`)
	if msg := s.CallErr(t, "guest_delete", map[string]any{"guest": "db", "confirm": true}); !strings.Contains(msg, "is protected from being removed") {
		t.Errorf("a protected guest = %q", msg)
	}
}

// offered is Proxmox's list of container templates, as a node reads it.
const offered = `[
	{"template":"alpine-3.20-default_20240908_amd64.tar.xz","section":"system","os":"alpine","version":"3.20","headline":"Alpine Linux 3.20","type":"lxc","package":"alpine-3.20-default"},
	{"template":"alpine-3.21-default_20241217_amd64.tar.xz","section":"system","os":"alpine","version":"3.21","headline":"Alpine Linux 3.21","type":"lxc","package":"alpine-3.21-default"},
	{"template":"debian-13-standard_13.1-2_amd64.tar.zst","section":"system","os":"debian-13","version":"13.1-2","headline":"Debian 13","type":"lxc","package":"debian-13-standard"}]`

// template_list says where each template on offer is held, and template_download fetches the newest that starts as asked, unless it is held.
func TestTemplatesAreListedAndFetched(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/aplinfo", offered)
	p.AnswerWhen("GET /nodes/pve1/storage/local/content", "content", "vztmpl", `[{"volid":"local:vztmpl/debian-13-standard_13.1-2_amd64.tar.zst","content":"vztmpl","format":"tzst","size":123}]`)
	upid := pvetest.UPID("pve1", "download", "", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /nodes/pve1/aplinfo", `"`+upid+`"`)
	p.Then("POST /nodes/pve1/aplinfo", func(pvetest.Request) { ended(p, upid, "download", "") })
	s := session(t, p, writes)

	rows := acctest.Rows(t, s.Call(t, "template_list", nil)["templates"], "templates")
	if len(rows) != 3 || rows[0]["template"] != "alpine-3.20-default_20240908_amd64.tar.xz" || len(acctest.Strs(t, rows[0]["downloaded"], "downloaded")) != 0 || !slices.Equal(acctest.Strs(t, rows[2]["downloaded"], "downloaded"), []string{"local:vztmpl/debian-13-standard_13.1-2_amd64.tar.zst"}) {
		t.Errorf("templates = %v", rows)
	}
	if held := acctest.Rows(t, s.Call(t, "template_list", map[string]any{"downloaded": true})["templates"], "templates"); len(held) != 1 || held[0]["os"] != "debian-13" {
		t.Errorf("those held = %v", held)
	}

	got := s.Call(t, "template_download", map[string]any{"template": "alpine-", "storage": "local"})
	if p.Last("POST /nodes/pve1/aplinfo").Sent("template") != `"alpine-3.21-default_20241217_amd64.tar.xz"` || got["volid"] != "local:vztmpl/alpine-3.21-default_20241217_amd64.tar.xz" {
		t.Errorf("template_download = %v", got)
	}
	if again := s.Call(t, "template_download", map[string]any{"template": "debian-13", "storage": "local"}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing: debian-13-standard_13.1-2_amd64.tar.zst is already on local") {
		t.Errorf("a template held = %v", again)
	}
	if msg := s.CallErr(t, "template_download", map[string]any{"template": "alpine-", "storage": "local-lvm"}); !strings.Contains(msg, "storage local-lvm does not hold container templates") {
		t.Errorf("a storage that holds none = %q", msg)
	}
}

// The pools are listed with what they hold, made, changed and removed once empty.
func TestPoolsAreMadeChangedAndRemoved(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /pools", `[{"poolid":"lab","comment":"the lab"},{"poolid":"empty"}]`)
	p.AnswerWhen("GET /pools", "poolid", "lab", `[{"poolid":"lab","comment":"the lab","members":[{"id":"lxc/101","type":"lxc","vmid":101,"node":"pve1"},{"id":"storage/pve1/local","type":"storage","storage":"local","node":"pve1"}]}]`)
	p.AnswerWhen("GET /pools", "poolid", "empty", `[{"poolid":"empty","members":[]}]`)
	p.FailWhen("GET /pools", "poolid", "new", 500, "pool 'new' does not exist")
	p.Answer("POST /pools", `null`)
	p.Then("POST /pools", func(pvetest.Request) {
		p.AnswerWhen("GET /pools", "poolid", "new", `[{"poolid":"new","members":[{"id":"qemu/100","type":"qemu","vmid":100,"node":"pve1"}]}]`)
	})
	p.Answer("PUT /pools", `null`)
	p.Answer("DELETE /pools", `null`)
	s := session(t, p, writes)

	lab := s.Call(t, "pool_get", map[string]any{"pool": "lab"})
	if guests := acctest.Rows(t, lab["guests"], "guests"); len(guests) != 1 || guests[0]["name"] != "db" || guests[0]["status"] != "stopped" || !slices.Equal(acctest.Strs(t, lab["storages"], "storages"), []string{"local"}) {
		t.Errorf("pool_get = %v", lab)
	}
	if pools := acctest.Rows(t, s.Call(t, "pool_list", nil)["pools"], "pools"); len(pools) != 2 || pools[0]["pool"] != "empty" {
		t.Errorf("pool_list = %v", pools)
	}

	made := s.Call(t, "pool_create", map[string]any{"pool": "new", "guests": []any{"web"}})
	if p.Last("POST /pools").Sent("poolid") != `"new"` || p.Last("PUT /pools").Sent("vms") != `"100"` || len(acctest.Rows(t, acctest.Object(t, made["pool"], "pool")["guests"], "guests")) != 1 {
		t.Errorf("pool_create = %v", made)
	}
	if again := s.Call(t, "pool_create", map[string]any{"pool": "lab"}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing: the pool lab is already there") {
		t.Errorf("a pool already there = %v", again)
	}

	changed := s.Call(t, "pool_set", map[string]any{"pool": "lab", "add_guests": []any{"web", "db"}, "remove_storages": []any{"local"}, "move": true})
	puts := p.Requests("PUT /pools")
	add, take := puts[len(puts)-2], puts[len(puts)-1]
	if add.Sent("vms") != `"100"` || add.Sent("allow-move") != "true" || take.Sent("storage") != `"local"` || take.Sent("delete") != "true" {
		t.Errorf("pool_set sent %s then %s", add.Body, take.Body)
	}
	if changes := acctest.Strs(t, changed["changes"], "changes"); !slices.Equal(changes, []string{"put 100 (web) in it", "took the storage local out of it"}) {
		t.Errorf("pool_set changes = %v", changes)
	}

	s.Call(t, "pool_set", map[string]any{"pool": "lab", "comment": ""})
	if sent := p.Last("PUT /pools"); sent.Sent("comment") != `""` || sent.Sent("vms") != "" {
		t.Errorf("taking the comment away sent %s", sent.Body)
	}

	if msg := s.CallErr(t, "pool_delete", map[string]any{"pool": "lab", "confirm": true}); !strings.Contains(msg, "the pool lab holds 1 guests and 1 storages, and only an empty pool is removed") {
		t.Errorf("a pool not empty = %q", msg)
	}
	if got := s.Call(t, "pool_delete", map[string]any{"pool": "empty", "confirm": true}); !acctest.BoolOf(got["removed"]) || p.Last("DELETE /pools").Query.Get("poolid") != "empty" {
		t.Errorf("pool_delete = %v", got)
	}
}

// Backup jobs are made with a setting of 0 sent, changed by what differs, the guests they take switched, and removed only with confirm.
func TestBackupJobsAreMadeChangedAndRemoved(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("POST /cluster/backup", `null`)
	p.Then("POST /cluster/backup", func(pvetest.Request) {
		p.Answer("GET /cluster/backup", `[{"id":"nightly","type":"vzdump","enabled":1,"schedule":"02:00","storage":"pbs1","all":1,"exclude":"900"},
			{"id":"lab-weekly","type":"vzdump","enabled":0,"schedule":"sat 03:00","storage":"local","pool":"lab","mode":"stop"},
			{"id":"backup-5d1e","type":"vzdump","enabled":0,"schedule":"sun 01:00","storage":"local","all":1,"exclude":"900"}]`)
	})
	p.Answer("GET /cluster/backup/nightly", `{"id":"nightly","type":"vzdump","enabled":1,"schedule":"02:00","storage":"pbs1","all":1,"exclude":"900","mode":"snapshot"}`)
	p.Answer("PUT /cluster/backup/nightly", `null`)
	p.Answer("DELETE /cluster/backup/lab-weekly", `null`)
	s := session(t, p, writes)

	made := s.Call(t, "backup_job_create", map[string]any{"schedule": "sun 01:00", "storage": "local", "all": true, "exclude": []any{"base-template"}, "keep": "keep-last=2", "enabled": false})
	sent := sentAs(p.Last("POST /cluster/backup"), "enabled", "all", "exclude", "prune-backups", "schedule")
	if sent["enabled"] != `"0"` || sent["all"] != `"1"` || sent["exclude"] != `"900"` || sent["prune-backups"] != `"keep-last=2"` || acctest.Object(t, made["job"], "job")["id"] != "backup-5d1e" {
		t.Errorf("backup_job_create sent %v and answered %v", sent, made)
	}
	if msg := s.CallErr(t, "backup_job_create", map[string]any{"schedule": "daily", "storage": "local-lvm", "all": true}); !strings.Contains(msg, "storage local-lvm does not hold backups") {
		t.Errorf("a storage that holds no backups = %q", msg)
	}

	changed := s.Call(t, "backup_job_update", map[string]any{"id": "nightly", "guests": []any{"web"}, "mode": "snapshot"})
	sent = sentAs(p.Last("PUT /cluster/backup/nightly"), "vmid", "delete", "mode")
	if sent["vmid"] != `"100"` || sent["delete"] != `"all,exclude"` || sent["mode"] != "" {
		t.Errorf("backup_job_update sent %v", sent)
	}
	if changes := acctest.Strs(t, changed["changes"], "changes"); !slices.Equal(changes, []string{"set vmid to 100", "took away all, which was 1", "took away exclude, which was 900"}) {
		t.Errorf("backup_job_update changes = %v", changes)
	}

	asked := s.Call(t, "backup_job_delete", map[string]any{"id": "lab-weekly"})
	if wouldGo := acctest.Strs(t, asked["would_go"], "would_go"); len(wouldGo) != 1 || wouldGo[0] != "the backup job lab-weekly, which backs up the guests of the pool lab to local at sat 03:00" || len(p.Requests("DELETE /cluster/backup/lab-weekly")) != 0 {
		t.Errorf("without confirm = %v", asked)
	}
	if got := s.Call(t, "backup_job_delete", map[string]any{"id": "lab-weekly", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("backup_job_delete = %v", got)
	}
}

// A guest made is answered once the cluster's list shows it by its name, which it does only once the node next reports, so a call made next finds it.
func TestAGuestMadeIsAnsweredOnceListedByName(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := pvetest.UPID("pve1", "qmcreate", "108", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /nodes/pve1/qemu", `"`+upid+`"`)
	p.Then("POST /nodes/pve1/qemu", func(pvetest.Request) {
		ended(p, upid, "qmcreate", "108")
		p.AnswerWhen("GET /cluster/resources", "type", "vm", "["+clusterGuests+`,{"id":"qemu/108","type":"qemu","vmid":108,"node":"pve1","status":"unknown"}]`)
		listed := 0
		p.Then("GET /cluster/resources", func(pvetest.Request) {
			listed++
			if listed == 2 {
				p.AnswerWhen("GET /cluster/resources", "type", "vm", "["+clusterGuests+`,{"id":"qemu/108","type":"qemu","vmid":108,"name":"app2","node":"pve1","status":"stopped","template":0}]`)
			}
		})
	})

	got := session(t, p, writes).Call(t, "guest_create", map[string]any{"type": "qemu", "name": "app2", "vmid": 108})
	if guest := acctest.Object(t, got["guest"], "guest"); guest["name"] != "app2" || guest["status"] != "stopped" || got["note"] != nil {
		t.Errorf("guest_create = %v, want the guest as listed by its name", got)
	}
}

// guest_create refuses what it cannot make before asking anything of PVE, and a node that is not up or not named where the cluster has more than one.
func TestAGuestThatCannotBeMadeIsRefused(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	s := session(t, p, writes)
	ct := map[string]any{"type": "lxc", "name": "x", "template": "local:vztmpl/x.tar.zst", "disk": "local-lvm:1"}

	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"type": "kvm", "name": "x"}, `type "kvm": want qemu for a virtual machine or lxc for a container`},
		{map[string]any{"type": "qemu", "name": " "}, "name is required"},
		{map[string]any{"type": "lxc", "name": "x", "template": "local:vztmpl/x.tar.zst"}, "disk is required for a container"},
		{map[string]any{"type": "qemu", "name": "x", "disk": "8G"}, `disk "8G": give the storage and the size in GiB`},
		{map[string]any{"type": "qemu", "name": "x", "privileged": true}, "template, privileged and ssh_public_keys are for a container"},
		{with(ct, "iso", "local:iso/x.iso"), "iso is for a virtual machine"},
		{with(ct, "node", "pve2"), `node "pve2" is not a node of the cluster that is up: the nodes up are pve1`},
		{with(ct, "password_file", filepath.Join(t.TempDir(), "none")), "none"},
	} {
		if msg := s.CallErr(t, "guest_create", c.args); !strings.Contains(msg, c.want) {
			t.Errorf("guest_create %v = %q, want %q in it", c.args, msg, c.want)
		}
	}

	p.Answer("GET /cluster/nextid", `"not a number"`)
	if msg := s.CallErr(t, "guest_create", ct); !strings.Contains(msg, `asking for a free guest id: the PVE gave "not a number"`) {
		t.Errorf("a free id that is not one = %q", msg)
	}

	p.Answer("GET /nodes", `[{"node":"pve1","status":"online"},{"node":"pve2","status":"online"}]`)
	if msg := s.CallErr(t, "guest_create", ct); !strings.Contains(msg, "node is required: the cluster has pve1, pve2") {
		t.Errorf("no node, of two = %q", msg)
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return strings.HasPrefix(c, "POST ") }) {
		t.Errorf("a refused guest was made: %v", p.Calls())
	}
}

// guest_create sends each common setting by PVE's name for it, for a virtual machine booting an installer and for a privileged container.
func TestAGuestIsMadeWithTheCommonSettings(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/nextid", `"108"`)
	madeBy(p, "POST /nodes/pve1/qemu", pvetest.UPID("pve1", "qmcreate", "108", "root@pam!mcp", time.Now().Unix()), "qmcreate", "108", `{"id":"qemu/108","type":"qemu","vmid":108,"name":"build","node":"pve1","status":"running","template":0}`)
	s := session(t, p, writes)

	s.Call(t, "guest_create", map[string]any{"type": "qemu", "name": "build", "cores": 4, "pool": "lab", "tags": []any{"ci", "temp"}, "description": "a build box", "on_boot": true, "start": true, "bridge": "vmbr0", "iso": "local:iso/debian-13.iso"})
	sent := sentAs(p.Last("POST /nodes/pve1/qemu"), "cores", "pool", "tags", "description", "onboot", "start", "net0", "ide2")
	want := map[string]string{"cores": `"4"`, "pool": `"lab"`, "tags": `"ci;temp"`, "description": `"a build box"`, "onboot": `"1"`, "start": `"1"`, "net0": `"virtio,bridge=vmbr0"`, "ide2": `"local:iso/debian-13.iso,media=cdrom"`}
	for k, v := range want {
		if sent[k] != v {
			t.Errorf("sent %s = %s, want %s", k, sent[k], v)
		}
	}

	dry := s.Call(t, "guest_create", map[string]any{"type": "lxc", "name": "box", "vmid": 109, "template": "local:vztmpl/x.tar.zst", "disk": "local-lvm:1", "privileged": true, "ssh_public_keys": "ssh-ed25519 AAAA made-up", "dry_run": true})
	if said := strings.Join(acctest.Strs(t, dry["changes"], "changes"), " "); !strings.Contains(said, "unprivileged=0") || !strings.Contains(said, "ssh-public-keys=") {
		t.Errorf("a privileged container's dry run = %v", dry)
	}
}

// guest_clone copies a container whole onto another node, says first what a dry run would make, and refuses a copy with no name.
func TestAContainerIsCopiedWholeToAnotherNode(t *testing.T) {
	t.Parallel()

	p := bothOnline(t)
	p.Answer("GET /nodes", `[{"node":"pve1","status":"online"},{"node":"pve2","status":"online"}]`)
	madeBy(p, "POST /nodes/pve1/lxc/101/clone", pvetest.UPID("pve1", "vzclone", "101", "root@pam!mcp", time.Now().Unix()), "vzclone", "101", `{"id":"lxc/110","type":"lxc","vmid":110,"name":"db2","node":"pve2","status":"stopped","template":0}`)
	s := session(t, p, writes)

	if msg := s.CallErr(t, "guest_clone", map[string]any{"guest": "db", "name": " "}); !strings.Contains(msg, "name is required: the copy's name") {
		t.Errorf("no name = %q", msg)
	}
	args := map[string]any{"guest": "db", "name": "db2", "vmid": 110, "node": "pve2", "full": true, "storage": "local-lvm", "dry_run": true}
	if dry := s.Call(t, "guest_clone", args); !slices.Contains(acctest.Strs(t, dry["changes"], "changes"), "would make a whole copy 110 (db2) of 101 (db) on pve2") || len(p.Requests("POST /nodes/pve1/lxc/101/clone")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}

	delete(args, "dry_run")
	got := s.Call(t, "guest_clone", args)
	if sent := sentAs(p.Last("POST /nodes/pve1/lxc/101/clone"), "newid", "hostname", "target", "full", "storage"); sent["hostname"] != `"db2"` || sent["target"] != `"pve2"` || sent["full"] != "true" || sent["storage"] != `"local-lvm"` {
		t.Errorf("sent %v", sent)
	}
	if !slices.Contains(acctest.Strs(t, got["changes"], "changes"), "made a whole copy 110 (db2) of 101 (db) on pve2") {
		t.Errorf("guest_clone = %v", got)
	}

	if linked := s.Call(t, "guest_clone", map[string]any{"guest": "base-template", "name": "web3", "vmid": 111, "full": false, "dry_run": true}); !slices.Contains(acctest.Strs(t, linked["changes"], "changes"), "would make a linked copy 111 (web3) of 900 (base-template) on pve1") {
		t.Errorf("a linked copy's dry run = %v", linked)
	}
}

// guest_config_set sets cloud-init's password from a file and never says it, refuses one for a container, and refuses being given nothing to do.
func TestCloudInitsPasswordIsSetFromAFile(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(file, []byte("correct horse\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := cluster(t)
	p.Answer("GET /nodes/pve1/qemu/100/config", `{"name":"web","memory":"1024","digest":"abc123"}`)
	p.Answer("PUT /nodes/pve1/qemu/100/config", `null`)
	p.Answer("GET /nodes/pve1/qemu/100/pending", `[]`)
	s := session(t, p, writes)

	if msg := s.CallErr(t, "guest_config_set", map[string]any{"guest": "db", "password_file": file}); !strings.Contains(msg, "a container's root password is set inside it") {
		t.Errorf("a container's password = %q", msg)
	}
	if msg := s.CallErr(t, "guest_config_set", map[string]any{"guest": "web"}); !strings.Contains(msg, "give settings to set or remove to take away") {
		t.Errorf("nothing to do = %q", msg)
	}
	if dry := s.Call(t, "guest_config_set", map[string]any{"guest": "web", "password_file": file, "dry_run": true}); !slices.Contains(acctest.Strs(t, dry["changes"], "changes"), "would set cloud-init's password of 100 (web)") || len(p.Requests("PUT /nodes/pve1/qemu/100/config")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}

	got := s.Call(t, "guest_config_set", map[string]any{"guest": "web", "password_file": file})
	if p.Last("PUT /nodes/pve1/qemu/100/config").Sent("cipassword") != `"correct horse"` || strings.Contains(fmt.Sprint(got), "correct horse") {
		t.Errorf("guest_config_set = %v, sent %s", got, p.Last("PUT /nodes/pve1/qemu/100/config").Body)
	}
}

// A virtual machine is made a template by a task followed to its end, after a dry run that says so; one is removed by a task still running when the
// wait is over, which is said.
func TestAVirtualMachineIsMadeATemplateAndRemoved(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/resources", `[]`)
	p.AnswerWhen("GET /cluster/resources", "type", "vm", `[{"id":"qemu/103","type":"qemu","vmid":103,"name":"gold","node":"pve1","status":"stopped","template":0}]`)
	made := pvetest.UPID("pve1", "qmtemplate", "103", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /nodes/pve1/qemu/103/template", `"`+made+`"`)
	p.Then("POST /nodes/pve1/qemu/103/template", func(pvetest.Request) {
		p.AnswerWhen("GET /cluster/resources", "type", "vm", `[{"id":"qemu/103","type":"qemu","vmid":103,"name":"gold","node":"pve1","status":"stopped","template":1}]`)
		ended(p, made, "qmtemplate", "103")
	})
	p.Answer("GET /nodes/pve1/qemu/103/config", `{"name":"gold","scsi0":"local-lvm:base-103-disk-0,size=4G","ide2":"local:iso/x.iso,media=cdrom","digest":"d"}`)
	p.Answer("GET /nodes/pve1/qemu/103/status/current", `{"status":"stopped","vmid":103}`)
	p.Answer("GET /nodes/pve1/qemu/103/snapshot", `[{"name":"current","running":0}]`)
	gone := pvetest.UPID("pve1", "qmdestroy", "103", "root@pam!mcp", time.Now().Unix())
	p.Answer("DELETE /nodes/pve1/qemu/103", `"`+gone+`"`)
	p.Then("DELETE /nodes/pve1/qemu/103", func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/tasks/"+gone+"/status", `{"upid":"`+gone+`","node":"pve1","status":"running","type":"qmdestroy","id":"103","user":"root@pam"}`)
	})
	s := session(t, p, everything)

	if dry := s.Call(t, "guest_template_convert", map[string]any{"guest": "gold", "dry_run": true}); !slices.Contains(acctest.Strs(t, dry["changes"], "changes"), "would make 103 (gold) a template") {
		t.Errorf("a dry run = %v", dry)
	}
	if got := s.Call(t, "guest_template_convert", map[string]any{"guest": "gold"}); acctest.Object(t, got["task"], "task")["upid"] != made {
		t.Errorf("guest_template_convert = %v", got)
	}

	asked := s.Call(t, "guest_delete", map[string]any{"guest": "gold"})
	if wouldGo := strings.Join(acctest.Strs(t, asked["would_go"], "would_go"), "; "); !strings.Contains(wouldGo, "its disk scsi0") || strings.Contains(wouldGo, "ide2") {
		t.Errorf("would go = %q", wouldGo)
	}
	if got := s.Call(t, "guest_delete", map[string]any{"guest": "gold", "confirm": true, "wait": 1}); acctest.Str(got["note"]) != "the task was still running when the wait was over: task_get follows it" {
		t.Errorf("guest_delete = %v", got)
	}
}

// Backup jobs are refused what PVE would refuse, left alone when already there or as asked, and only described on a dry run or without confirm.
func TestBackupJobsAreRefusedLeftAloneOrOnlyDescribed(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/backup", `[
		{"id":"nightly","type":"vzdump","enabled":1,"schedule":"02:00","storage":"pbs1","all":1,"exclude":"900","mode":"snapshot"},
		{"id":"lab-weekly","type":"vzdump","enabled":0,"schedule":"sat 03:00","storage":"local","pool":"lab","mode":"stop","compress":"zstd"},
		{"id":"db-only","type":"vzdump","enabled":1,"schedule":"03:00","storage":"local","vmid":"101,102"}]`)
	p.Answer("GET /cluster/backup/nightly", `{"id":"nightly","type":"vzdump","enabled":1,"schedule":"02:00","storage":"pbs1","all":1,"exclude":"900","mode":"snapshot"}`)
	p.Answer("GET /cluster/backup/lab-weekly", `{"id":"lab-weekly","type":"vzdump","enabled":0,"schedule":"sat 03:00","storage":"local","pool":"lab","mode":"stop","compress":"zstd"}`)
	p.Answer("GET /pools", `[{"poolid":"lab"}]`)
	p.AnswerWhen("GET /pools", "poolid", "lab", `[{"poolid":"lab","members":[]}]`)
	s := session(t, p, everything)

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"backup_job_update", map[string]any{"id": " ", "mode": "stop"}, "id is required"},
		{"backup_job_update", map[string]any{"id": "hourly", "mode": "stop"}, `there is no backup job "hourly": there are `},
		{"backup_job_create", map[string]any{"schedule": " ", "storage": "local", "all": true}, "schedule is required"},
		{"backup_job_create", map[string]any{"schedule": "daily", "all": true}, "storage is required"},
		{"backup_job_create", map[string]any{"schedule": "daily", "storage": "local"}, "give all, guests or pool"},
		{"backup_job_create", map[string]any{"schedule": "daily", "storage": "local", "all": true, "pool": "lab"}, "give one of all, guests and pool"},
		{"backup_job_create", map[string]any{"schedule": "daily", "storage": "local", "pool": "lab", "exclude": []any{"web"}}, "exclude goes with all"},
		{"backup_job_create", map[string]any{"schedule": "daily", "storage": "local", "pool": "nopool"}, "nopool"},
		{"backup_job_create", map[string]any{"schedule": "daily", "storage": "local", "all": true, "mode": "fast"}, `mode "fast": want snapshot, suspend or stop`},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}

	if again := s.Call(t, "backup_job_create", map[string]any{"id": "nightly", "schedule": "02:00", "storage": "pbs1", "all": true}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing: the backup job nightly is already there") {
		t.Errorf("a job there already = %v", again)
	}
	if same := s.Call(t, "backup_job_update", map[string]any{"id": "nightly", "all": true, "mode": "snapshot"}); !strings.Contains(acctest.Str(same["note"]), "nothing needed doing: the backup job nightly is already as asked") {
		t.Errorf("a job already as asked = %v", same)
	}

	dry := s.Call(t, "backup_job_create", map[string]any{"id": "weekly-db", "schedule": "sun 05:00", "storage": "local", "pool": "lab", "compress": "zstd", "dry_run": true})
	if said := strings.Join(acctest.Strs(t, dry["changes"], "changes"), " "); !strings.Contains(said, "id=weekly-db") || !strings.Contains(said, "pool=lab") || !strings.Contains(said, "compress=zstd") {
		t.Errorf("a dry run of making one = %v", dry)
	}
	changed := s.Call(t, "backup_job_update", map[string]any{"id": "lab-weekly", "guests": []any{"db"}, "dry_run": true})
	if changes := acctest.Strs(t, changed["changes"], "changes"); !slices.Contains(changes, "would set vmid to 101") || !slices.Contains(changes, "would take away pool, which is lab") {
		t.Errorf("a dry run of changing one = %v", changed)
	}
	asked := s.Call(t, "backup_job_delete", map[string]any{"id": "db-only"})
	if wouldGo := acctest.Strs(t, asked["would_go"], "would_go"); !slices.Equal(wouldGo, []string{"the backup job db-only, which backs up the guests 101, 102 to local at 03:00"}) {
		t.Errorf("without confirm = %v", asked)
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}
}

// Pools are refused a name PVE would refuse, left alone when already as asked, and only described on a dry run or without confirm.
func TestPoolsAreRefusedLeftAloneOrOnlyDescribed(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /pools", `[{"poolid":"lab","comment":"the lab"},{"poolid":"empty"}]`)
	p.AnswerWhen("GET /pools", "poolid", "lab", `[{"poolid":"lab","comment":"the lab","members":[{"id":"lxc/101","type":"lxc","vmid":101,"node":"pve1"},{"id":"qemu/100","type":"qemu","vmid":100,"node":"pve1"},{"id":"storage/pve1/local","type":"storage","storage":"local","node":"pve1"}]}]`)
	p.AnswerWhen("GET /pools", "poolid", "empty", `[{"poolid":"empty","members":[]}]`)
	p.FailWhen("GET /pools", "poolid", "new", 500, "pool 'new' does not exist")
	p.Answer("PUT /pools", `null`)
	s := session(t, p, writes)

	if msg := s.CallErr(t, "pool_get", map[string]any{"pool": " "}); !strings.Contains(msg, "pool is required") {
		t.Errorf("no pool = %q", msg)
	}
	if msg := s.CallErr(t, "pool_create", map[string]any{"pool": "-lab"}); !strings.Contains(msg, `pool "-lab": a name is letters, digits, dots, dashes and underscores`) {
		t.Errorf("a name PVE refuses = %q", msg)
	}
	if msg := s.CallErr(t, "pool_create", map[string]any{"pool": "new", "storages": []any{"nowhere"}}); !strings.Contains(msg, `there is no storage "nowhere"`) {
		t.Errorf("a storage there is none of = %q", msg)
	}
	if got := s.Call(t, "pool_set", map[string]any{"pool": "lab", "comment": "the lab", "add_guests": []any{"db"}, "add_storages": []any{"local"}, "remove_storages": []any{"local-lvm"}}); !strings.Contains(acctest.Str(got["note"]), "nothing needed doing: the pool lab is already as asked") {
		t.Errorf("a pool already as asked = %v", got)
	}
	if got := s.Call(t, "pool_delete", map[string]any{"pool": "empty"}); acctest.Str(got["note"]) != "nothing was removed: confirm removes it" {
		t.Errorf("without confirm = %v", got)
	}

	made := s.Call(t, "pool_create", map[string]any{"pool": "new", "storages": []any{"local-lvm"}, "dry_run": true})
	if changes := acctest.Strs(t, made["changes"], "changes"); !slices.Contains(changes, "would put the storage local-lvm in it") {
		t.Errorf("a dry run of making one = %v", made)
	}
	changed := s.Call(t, "pool_set", map[string]any{"pool": "lab", "add_storages": []any{"local-lvm"}, "remove_guests": []any{"web"}, "dry_run": true})
	if changes := acctest.Strs(t, changed["changes"], "changes"); !slices.Equal(changes, []string{"would put the storage local-lvm in it", "would take 100 (web) out of it"}) {
		t.Errorf("a dry run of changing one = %v", changed)
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}

	s.Call(t, "pool_set", map[string]any{"pool": "lab", "add_storages": []any{"local-lvm"}})
	if sent := sentAs(p.Last("PUT /pools"), "poolid", "storage"); sent["storage"] != `"local-lvm"` {
		t.Errorf("putting a storage in sent %v", sent)
	}
}

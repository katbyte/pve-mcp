package tools

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// web's configuration: a disk of 8G and an installer image.
const webConfig = `{"name":"web","scsi0":"local-lvm:vm-100-disk-0,iothread=1,size=8G","ide2":"local:iso/installer.iso,media=cdrom","agent":"1","digest":"c1"}`

// A backup is restored as a new guest, or over a stopped one of its kind with replace; one taken, running or of another kind is refused.
func TestAGuestIsRestoredFromABackup(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	ct, vm := "local:backup/vzdump-lxc-101-2026_12_20-02_00_00.tar.zst", "local:backup/vzdump-qemu-100-2026_12_20-02_00_00.vma.zst"
	made := pvetest.UPID("pve1", "vzrestore", "105", "root@pam!mcp", time.Now().Unix())
	over := pvetest.UPID("pve1", "vzrestore", "101", "root@pam!mcp", time.Now().Unix()+1)
	p.AnswerWhen("GET /nodes/pve1/storage/local/content", "content", "backup", `[{"volid":"`+ct+`","content":"backup","subtype":"lxc","vmid":101,"format":"tar.zst"},{"volid":"`+vm+`","content":"backup","subtype":"qemu","vmid":100,"format":"vma.zst"}]`)
	p.Answer("GET /cluster/nextid", `"105"`)
	p.Answer("POST /nodes/pve1/lxc", `"`+made+`"`)
	p.Then("POST /nodes/pve1/lxc", func(req pvetest.Request) {
		if req.Sent("vmid") == `"101"` {
			ended(p, over, "vzrestore", "101")
			p.Answer("POST /nodes/pve1/lxc", `"`+over+`"`)

			return
		}
		ended(p, made, "vzrestore", "105")
		p.AnswerWhen("GET /cluster/resources", "type", "vm", "["+clusterGuests+`,{"id":"lxc/105","type":"lxc","vmid":105,"name":"db-copy","node":"pve1","status":"stopped"}]`)
	})
	s := session(t, p, everything)

	got := s.Call(t, "guest_restore", map[string]any{"backup": ct, "name": "db-copy", "unique": true, "wait": 5})
	sent := sentAs(p.Last("POST /nodes/pve1/lxc"), "vmid", "ostemplate", "restore", "unique", "force", "hostname")
	if sent["vmid"] != `"105"` || sent["ostemplate"] != `"`+ct+`"` || sent["restore"] != `"1"` || sent["unique"] != `"1"` || sent["force"] != "" || sent["hostname"] != `"db-copy"` {
		t.Errorf("restoring sent %v", sent)
	}
	if g := acctest.Object(t, got["guest"], "guest"); acctest.Num(t, g["vmid"], "vmid") != 105 || g["name"] != "db-copy" {
		t.Errorf("guest_restore = %v", got)
	}

	replaced := s.Call(t, "guest_restore", map[string]any{"backup": ct, "vmid": 101, "replace": true, "wait": 5})
	if p.Last("POST /nodes/pve1/lxc").Sent("force") != `"1"` || !slices.Contains(acctest.Strs(t, replaced["changes"], "changes"), "replaced the disks of 101 (db) with the backup's") {
		t.Errorf("restoring over db = %v", replaced)
	}
	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"backup": ct, "vmid": 101}, "or replace to restore over it"},
		{map[string]any{"backup": ct, "vmid": 100, "replace": true}, "is a virtual machine and the backup is of a container"},
		{map[string]any{"backup": vm, "vmid": 100, "replace": true}, "is running: stop it before"},
		{map[string]any{"backup": "local:backup/none.vma.zst"}, "holds no backup"},
	} {
		if msg := s.CallErr(t, "guest_restore", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%v = %q, want %q", c.args, msg, c.says)
		}
	}
}

// With both nodes up, a backup on storage each node has its own of is restored on the node it is on.
func TestABackupIsRestoredOnTheNodeItIsOn(t *testing.T) {
	t.Parallel()

	p := bothOnline(t)
	p.Answer("GET /nodes", `[{"node":"pve1","status":"online","maxcpu":8,"maxmem":17179869184},{"node":"pve2","status":"online","maxcpu":8,"maxmem":17179869184}]`)
	ct := "local:backup/vzdump-lxc-101-2026_12_20-02_00_00.tar.zst"
	made := pvetest.UPID("pve1", "vzrestore", "105", "root@pam!mcp", time.Now().Unix())
	p.AnswerWhen("GET /nodes/pve1/storage/local/content", "content", "backup", `[{"volid":"`+ct+`","content":"backup","subtype":"lxc","vmid":101,"format":"tar.zst"}]`)
	p.Answer("GET /cluster/nextid", `"105"`)
	p.Answer("POST /nodes/pve1/lxc", `"`+made+`"`)
	p.Then("POST /nodes/pve1/lxc", func(pvetest.Request) {
		ended(p, made, "vzrestore", "105")
		p.AnswerWhen("GET /cluster/resources", "type", "vm", "["+clusterGuests+`,{"id":"lxc/105","type":"lxc","vmid":105,"name":"db","node":"pve1","status":"stopped"}]`)
	})

	session(t, p, everything).Call(t, "guest_restore", map[string]any{"backup": ct, "wait": 5})
	if len(p.Requests("POST /nodes/pve1/lxc")) != 1 {
		t.Errorf("restoring sent %v", p.Calls())
	}
}

// A disk is grown to a size, never shrunk, and moved to another storage or given to another guest; an installer image is not a disk.
func TestAGuestsDisksAreGrownAndMoved(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	grown := pvetest.UPID("pve1", "resize", "100", "root@pam!mcp", time.Now().Unix())
	moved := pvetest.UPID("pve1", "qmmove", "100", "root@pam!mcp", time.Now().Unix()+1)
	p.Answer("GET /nodes/pve1/qemu/100/config", webConfig)
	p.Answer("GET /nodes/pve1/qemu/900/config", `{"name":"base-template","template":1,"digest":"c9"}`)
	p.Answer("PUT /nodes/pve1/qemu/100/resize", `"`+grown+`"`)
	p.Then("PUT /nodes/pve1/qemu/100/resize", func(pvetest.Request) {
		ended(p, grown, "resize", "100")
		p.Answer("GET /nodes/pve1/qemu/100/config", strings.Replace(webConfig, "size=8G", "size=20G", 1))
	})
	p.Answer("POST /nodes/pve1/qemu/100/move_disk", `"`+moved+`"`)
	p.Then("POST /nodes/pve1/qemu/100/move_disk", func(pvetest.Request) { ended(p, moved, "qmmove", "100") })
	s := session(t, p, everything)

	if same := s.Call(t, "guest_disk_resize", map[string]any{"guest": "web", "disk": "scsi0", "size": "8G"}); !strings.Contains(acctest.Str(same["note"]), "is 8.0 GiB already") {
		t.Errorf("the size it is = %v", same)
	}
	got := s.Call(t, "guest_disk_resize", map[string]any{"guest": "web", "disk": "scsi0", "size": "20g", "wait": 5})
	if sent := sentAs(p.Last("PUT /nodes/pve1/qemu/100/resize"), "disk", "size", "digest"); sent["size"] != `"20G"` || sent["digest"] != `"c1"` || !strings.Contains(acctest.Str(got["disk"]), "size=20G") {
		t.Errorf("growing sent %v and answered %v", sent, got)
	}
	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"guest": "web", "disk": "scsi0", "size": "4G"}, "PVE never shrinks a disk"},
		{map[string]any{"guest": "web", "disk": "ide2", "size": "20G"}, "ide2 of 100 (web) is not a disk"},
		{map[string]any{"guest": "web", "disk": "scsi5", "size": "20G"}, "has no disk scsi5: it has scsi0"},
		{map[string]any{"guest": "web", "disk": "scsi0", "size": "big"}, "is not a size as PVE writes it"},
	} {
		if msg := s.CallErr(t, "guest_disk_resize", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%v = %q, want %q", c.args, msg, c.says)
		}
	}

	if same := s.Call(t, "guest_disk_move", map[string]any{"guest": "web", "disk": "scsi0", "storage": "local-lvm"}); !strings.Contains(acctest.Str(same["note"]), "is on local-lvm already") {
		t.Errorf("a disk on that storage already = %v", same)
	}
	out := s.Call(t, "guest_disk_move", map[string]any{"guest": "web", "disk": "scsi0", "storage": "local", "format": "qcow2", "delete_source": true, "wait": 5})
	if sent := sentAs(p.Last("POST /nodes/pve1/qemu/100/move_disk"), "disk", "storage", "format", "delete", "digest"); sent["storage"] != `"local"` || sent["delete"] != `"1"` || sent["format"] != `"qcow2"` {
		t.Errorf("moving sent %v", sent)
	}
	if !slices.Equal(acctest.Strs(t, out["changes"], "changes"), []string{"moved scsi0 of 100 (web) from local-lvm to local"}) {
		t.Errorf("guest_disk_move = %v", out)
	}
	s.Call(t, "guest_disk_move", map[string]any{"guest": "web", "disk": "scsi0", "to_guest": "900", "to_disk": "scsi1", "wait": 5})
	if sent := sentAs(p.Last("POST /nodes/pve1/qemu/100/move_disk"), "disk", "target-vmid", "target-disk"); sent["target-vmid"] != `"900"` || sent["target-disk"] != `"scsi1"` {
		t.Errorf("giving the disk away sent %v", sent)
	}
	if msg := s.CallErr(t, "guest_disk_move", map[string]any{"guest": "web", "disk": "scsi0", "to_guest": "db"}); !strings.Contains(msg, "only as a virtual machine on pve1") {
		t.Errorf("giving a disk to a container = %q", msg)
	}
}

// A machine's agent is asked its system, host name and addresses, or one command; a machine whose agent does not answer says so, and a container is
// refused.
func TestAGuestsAgentIsAsked(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("POST /nodes/pve1/qemu/100/agent", `{"result":{}}`)
	p.Then("POST /nodes/pve1/qemu/100/agent", func(req pvetest.Request) {
		p.Answer("POST /nodes/pve1/qemu/100/agent", map[string]string{
			`"get-osinfo"`:             `{"result":{"name":"Debian GNU/Linux","pretty-name":"Debian GNU/Linux 13 (trixie)"}}`,
			`"get-host-name"`:          `{"result":{"host-name":"web"}}`,
			`"network-get-interfaces"`: `{"result":[{"name":"lo","ip-addresses":[{"ip-address":"127.0.0.1","prefix":8}]},{"name":"eth0","hardware-address":"bc:24:11:00:00:01","ip-addresses":[{"ip-address":"192.0.2.21","prefix":24},{"ip-address":"2001:db8::21","prefix":64}]}]}`,
			`"get-time"`:               `{"result":1798200000000000000}`,
		}[req.Sent("command")])
	})
	p.Fail("POST /nodes/pve1/qemu/900/agent", http.StatusInternalServerError, "VM 900 is not running")
	s := session(t, p, everything)

	got := s.Call(t, "guest_agent", map[string]any{"guest": "web"})
	addrs := acctest.Rows(t, got["addresses"], "addresses")
	if got["system"] != "Debian GNU/Linux 13 (trixie)" || got["host_name"] != "web" || len(addrs) != 1 || !slices.Equal(acctest.Strs(t, addrs[0]["addresses"], "addresses"), []string{"192.0.2.21/24", "2001:db8::21/64"}) {
		t.Errorf("guest_agent = %v", got)
	}
	if one := s.Call(t, "guest_agent", map[string]any{"guest": "web", "command": "get-time"}); one["result"] == nil || !acctest.BoolOf(one["running"]) {
		t.Errorf("one command = %v", one)
	}
	if down := s.Call(t, "guest_agent", map[string]any{"guest": "900"}); acctest.BoolOf(down["running"]) || !strings.Contains(acctest.Str(down["note"]), "does not answer") {
		t.Errorf("an agent not running = %v", down)
	}
	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"guest": "db"}, "is a container, which has no guest agent"},
		{map[string]any{"guest": "web", "command": "shutdown"}, "is not something the agent is asked here"},
	} {
		if msg := s.CallErr(t, "guest_agent", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%v = %q, want %q", c.args, msg, c.says)
		}
	}
}

// Many guests are started in one task, those running already left out, and moved to a node, which migrate needs.
func TestManyGuestsAreActedOnAtOnce(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	started := pvetest.UPID("pve1", "startall", "", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /cluster/bulk-action/guest/start", `"`+started+`"`)
	// the cluster's list still says db is stopped once it has started; its node says it runs
	p.Then("POST /cluster/bulk-action/guest/start", func(pvetest.Request) {
		ended(p, started, "startall", "")
		p.Answer("GET /nodes/pve1/lxc/101/status/current", `{"status":"running","vmid":101}`)
	})
	s := session(t, p, everything)

	if dry := s.Call(t, "guest_bulk", map[string]any{"action": "start", "guests": []any{"web", "db", "101"}, "dry_run": true}); !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would start 101 (db)"}) || !strings.Contains(acctest.Str(dry["note"]), "100 (web) is running already") {
		t.Errorf("a dry run = %v", dry)
	}
	got := s.Call(t, "guest_bulk", map[string]any{"action": "start", "guests": []any{"web", "db"}, "workers": 2, "wait": 5})
	if sent := sentAs(p.Last("POST /cluster/bulk-action/guest/start"), "vms", "max-workers"); sent["vms"] != `"101"` || sent["max-workers"] != `"2"` || !slices.Equal(statusesOf(t, got), []string{"running", "running"}) {
		t.Errorf("starting sent %v and answered %v", sent, got)
	}
	if dry := s.Call(t, "guest_bulk", map[string]any{"action": "shutdown", "guests": []any{"db"}, "dry_run": true}); !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would shutdown 101 (db)"}) {
		t.Errorf("shutting down a guest the cluster's list says is stopped, and its node says runs = %v", dry)
	}
	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"action": "migrate", "guests": []any{"web"}}, "target is required for migrate"},
		{map[string]any{"action": "reboot", "guests": []any{"web"}}, "is not start, shutdown, suspend or migrate"},
		{map[string]any{"action": "start", "guests": []any{}}, "give the guests to act on"},
	} {
		if msg := s.CallErr(t, "guest_bulk", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%v = %q, want %q", c.args, msg, c.says)
		}
	}
}

// statusesOf is the state of each guest an answer lists, in its order.
func statusesOf(t *testing.T, got map[string]any) []string {
	t.Helper()

	rows := acctest.Rows(t, got["guests"], "guests")
	out := make([]string, 0, len(rows))
	for _, g := range rows {
		out = append(out, acctest.Str(g["status"]))
	}

	return out
}

// A restore, a disk grown or moved, and a bulk action are each described on a dry run; a backup with no kind given is taken by its format, an agent
// command that answers nothing still says the agent runs, and a bulk move or shutdown sends what it was given.
func TestGuestUpkeepIsDescribedAndSentAsGiven(t *testing.T) {
	t.Parallel()

	p := bothOnline(t)
	vm, old := "local:backup/vzdump-qemu-100-2026_12_20-02_00_00.vma.zst", "local:backup/vzdump-qemu-104-2026_01_01-02_00_00.vma.zst"
	p.AnswerWhen("GET /nodes/pve1/storage/local/content", "content", "backup", `[{"volid":"`+vm+`","content":"backup","subtype":"qemu","vmid":100,"format":"vma.zst"},{"volid":"`+old+`","content":"backup","vmid":104,"format":"vma.zst"}]`)
	p.Answer("GET /cluster/nextid", `"105"`)
	p.Answer("GET /nodes/pve1/qemu/100/config", webConfig)
	p.Answer("GET /nodes/pve1/lxc/101/config", `{"hostname":"db","rootfs":"local-lvm:vm-101-disk-0,size=1G","digest":"d"}`)
	p.Answer("POST /nodes/pve1/qemu/100/agent", `{}`)
	for _, action := range []string{"migrate", "shutdown"} {
		upid := pvetest.UPID("pve1", action+"all", "", "root@pam!mcp", time.Now().Unix())
		p.Answer("POST /cluster/bulk-action/guest/"+action, `"`+upid+`"`)
		p.Then("POST /cluster/bulk-action/guest/"+action, func(pvetest.Request) { ended(p, upid, action+"all", "") })
	}
	s := session(t, p, everything)

	for _, c := range []struct {
		tool string
		args map[string]any
		said string
	}{
		{"guest_restore", map[string]any{"backup": vm, "dry_run": true}, "would restore " + vm + " as the virtual machine 105 on pve1"},
		{"guest_restore", map[string]any{"backup": old, "dry_run": true}, "would restore " + old + " as the virtual machine 105 on pve1"},
		{"guest_disk_resize", map[string]any{"guest": "web", "disk": "scsi0", "size": "20G", "dry_run": true}, "scsi0"},
		{"guest_disk_move", map[string]any{"guest": "db", "disk": "rootfs", "storage": "local", "dry_run": true}, "rootfs"},
	} {
		got := s.Call(t, c.tool, c.args)
		if said := strings.Join(acctest.Strs(t, got["changes"], "changes"), " "); !strings.Contains(said, c.said) {
			t.Errorf("%s's dry run = %v, want %q in what it says", c.tool, got, c.said)
		}
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}

	if msg := s.CallErr(t, "guest_disk_move", map[string]any{"guest": "web", "disk": "scsi0"}); !strings.Contains(msg, "give storage to move it to, or to_guest to give it to") {
		t.Errorf("a move to nowhere = %q", msg)
	}
	if got := s.Call(t, "guest_agent", map[string]any{"guest": "web", "command": "ping"}); !acctest.BoolOf(got["running"]) || got["result"] != nil {
		t.Errorf("an agent command answering nothing = %v", got)
	}

	s.Call(t, "guest_bulk", map[string]any{"action": "migrate", "guests": []any{"web"}, "target": "pve2", "online": true, "with_local_disks": true, "wait": 5})
	if sent := sentAs(p.Last("POST /cluster/bulk-action/guest/migrate"), "target", "online", "with-local-disks"); sent["target"] != `"pve2"` || sent["online"] != `"1"` || sent["with-local-disks"] != `"1"` {
		t.Errorf("a bulk move sent %v", sent)
	}
	s.Call(t, "guest_bulk", map[string]any{"action": "shutdown", "guests": []any{"web"}, "force_stop": true, "timeout": 60, "wait": 5})
	if sent := sentAs(p.Last("POST /cluster/bulk-action/guest/shutdown"), "force-stop", "timeout"); sent["force-stop"] != `"1"` || sent["timeout"] != `"60"` {
		t.Errorf("a bulk shutdown sent %v", sent)
	}
}

package tools

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// paused is the state PVE answers for virtual machine 100 paused: running, as its process is, with QEMU's own word for what it is doing.
const paused = `{"status":"running","qmpstatus":"paused","vmid":100}`

// A running machine is paused, left alone once paused, refused anything else then, and resumed.
func TestAMachineIsPausedAndResumed(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	pause := pvetest.UPID("pve1", "qmpause", "100", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /nodes/pve1/qemu/100/status/suspend", `"`+pause+`"`)
	p.Then("POST /nodes/pve1/qemu/100/status/suspend", func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/qemu/100/status/current", paused)
		ended(p, pause, "qmpause", "100")
	})
	s := session(t, p, writes)

	if got := s.Call(t, "guest_suspend", map[string]any{"guest": "web"}); got["status"] != "paused" || !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"paused 100 (web) on pve1"}) {
		t.Errorf("guest_suspend = %v", got)
	}
	if sent := p.Last("POST /nodes/pve1/qemu/100/status/suspend"); sent.Sent("todisk") != "" {
		t.Errorf("pausing sent %s", sent.Body)
	}
	if again := s.Call(t, "guest_suspend", map[string]any{"guest": "web"}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing: 100 (web) is already paused") || len(p.Requests("POST /nodes/pve1/qemu/100/status/suspend")) != 1 {
		t.Errorf("pausing it again = %v", again)
	}
	for _, tool := range []string{"guest_start", "guest_shutdown", "guest_reboot", "guest_reset"} {
		if msg := s.CallErr(t, tool, map[string]any{"guest": "web"}); !strings.Contains(msg, "is paused, and heeds nothing until it is resumed: guest_resume resumes it") {
			t.Errorf("%s while paused = %q", tool, msg)
		}
	}

	resume := pvetest.UPID("pve1", "qmresume", "100", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /nodes/pve1/qemu/100/status/resume", `"`+resume+`"`)
	p.Then("POST /nodes/pve1/qemu/100/status/resume", func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/qemu/100/status/current", `{"status":"running","qmpstatus":"running","vmid":100}`)
		ended(p, resume, "qmresume", "100")
	})
	if got := s.Call(t, "guest_resume", map[string]any{"guest": "100"}); got["status"] != "running" || !acctest.BoolOf(acctest.Object(t, got["task"], "task")["ok"]) {
		t.Errorf("guest_resume = %v", got)
	}
	if again := s.Call(t, "guest_resume", map[string]any{"guest": "100"}); !strings.Contains(acctest.Str(again["note"]), "already running") {
		t.Errorf("resuming a running machine = %v", again)
	}
}

// A machine put to disk is sent where to save its memory, then left stopped by a stop or a shutdown, and resumed by guest_resume.
func TestAMachineIsPutToDiskAndBroughtBack(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := pvetest.UPID("pve1", "qmsuspend", "100", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /nodes/pve1/qemu/100/status/suspend", `"`+upid+`"`)
	p.Then("POST /nodes/pve1/qemu/100/status/suspend", func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/qemu/100/status/current", `{"status":"stopped","qmpstatus":"stopped","lock":"suspended","vmid":100}`)
		ended(p, upid, "qmsuspend", "100")
	})
	s := session(t, p, writes)

	if dry := s.Call(t, "guest_suspend", map[string]any{"guest": "web", "to_disk": true, "dry_run": true}); !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would save to disk and stop 100 (web) on pve1, which is running"}) || len(p.Requests("POST /nodes/pve1/qemu/100/status/suspend")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}
	if got := s.Call(t, "guest_suspend", map[string]any{"guest": "web", "to_disk": true, "state_storage": "local-lvm"}); got["status"] != "hibernated" {
		t.Errorf("guest_suspend to disk = %v", got)
	}
	if sent := sentAs(p.Last("POST /nodes/pve1/qemu/100/status/suspend"), "todisk", "statestorage"); sent["todisk"] != "true" || sent["statestorage"] != `"local-lvm"` {
		t.Errorf("putting it to disk sent %v", sent)
	}
	for _, tool := range []string{"guest_stop", "guest_shutdown"} {
		if got := s.Call(t, tool, map[string]any{"guest": "web"}); !strings.Contains(acctest.Str(got["note"]), "already stopped, with its memory saved to disk: guest_resume brings it back") {
			t.Errorf("%s once put to disk = %v", tool, got)
		}
	}

	resume := pvetest.UPID("pve1", "qmresume", "100", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /nodes/pve1/qemu/100/status/resume", `"`+resume+`"`)
	p.Then("POST /nodes/pve1/qemu/100/status/resume", func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/qemu/100/status/current", `{"status":"running","qmpstatus":"running","vmid":100}`)
		ended(p, resume, "qmresume", "100")
	})
	if got := s.Call(t, "guest_resume", map[string]any{"guest": "web"}); got["status"] != "running" {
		t.Errorf("resuming it from disk = %v", got)
	}
}

// A running machine is reset at once; a container, a stopped machine, and a storage for the memory given without putting it to disk are refused.
func TestAMachineIsResetAndTheRestRefused(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := pvetest.UPID("pve1", "qmreset", "100", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /nodes/pve1/qemu/100/status/reset", `"`+upid+`"`)
	p.Then("POST /nodes/pve1/qemu/100/status/reset", func(pvetest.Request) { ended(p, upid, "qmreset", "100") })
	s := session(t, p, writes)

	if got := s.Call(t, "guest_reset", map[string]any{"guest": "web"}); got["status"] != "running" || !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"reset 100 (web) on pve1"}) {
		t.Errorf("guest_reset = %v", got)
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"guest_suspend", map[string]any{"guest": "db"}, "101 (db) is a container, and only a virtual machine is paused"},
		{"guest_resume", map[string]any{"guest": "db"}, "101 (db) is a container, and only a virtual machine is resumed"},
		{"guest_reset", map[string]any{"guest": "db"}, "101 (db) is a container, and only a virtual machine is reset"},
		{"guest_suspend", map[string]any{"guest": "web", "state_storage": "local-lvm"}, "state_storage is where to_disk saves the memory"},
		{"guest_resume", map[string]any{"guest": "900"}, "is stopped, and only a paused or hibernated guest is resumed: guest_start starts it"},
		{"guest_reset", map[string]any{"guest": "900"}, "is stopped, and only a running guest is reset"},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}
}

// A snapshot's words are written, taken away, and left alone when already as asked; what it holds is never touched.
func TestASnapshotsWordsAreChanged(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/qemu/100/snapshot", `[{"name":"before","snaptime":1700000000,"description":"before the upgrade\n"},{"name":"current"}]`)
	p.Answer("PUT /nodes/pve1/qemu/100/snapshot/before/config", `null`)
	s := session(t, p, writes)

	if got := s.Call(t, "guest_snapshot_update", map[string]any{"guest": "web", "snapshot": "before", "description": "before the upgrade"}); !strings.Contains(acctest.Str(got["note"]), "nothing needed doing") {
		t.Errorf("the same words = %v", got)
	}
	if dry := s.Call(t, "guest_snapshot_update", map[string]any{"guest": "web", "snapshot": "before", "description": "kept", "dry_run": true}); !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{`would write "kept" on the snapshot before of 100 (web)`}) {
		t.Errorf("a dry run = %v", dry)
	}
	if got := s.Call(t, "guest_snapshot_update", map[string]any{"guest": "web", "snapshot": "before", "description": ""}); !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"took away what the snapshot before of 100 (web) says"}) {
		t.Errorf("taking the words away = %v", got)
	}
	if sent := p.Last("PUT /nodes/pve1/qemu/100/snapshot/before/config"); sent.Sent("description") != `""` || len(p.Requests("PUT /nodes/pve1/qemu/100/snapshot/before/config")) != 1 {
		t.Errorf("the snapshot was sent %s", sent.Body)
	}
	if msg := s.CallErr(t, "guest_snapshot_update", map[string]any{"guest": "web", "snapshot": "after", "description": "x"}); !strings.Contains(msg, `has no snapshot "after"; it has before`) {
		t.Errorf("a snapshot it does not have = %q", msg)
	}
}

// A machine's cloud-init is read with what waits for its drive, its keys as written and its file without the password, and the drive is made again.
func TestAMachinesCloudinitIsReadAndItsDriveMadeAgain(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/qemu/100/config", `{"name":"web","ide2":"local-lvm:vm-100-cloudinit,media=cdrom","digest":"c1"}`)
	p.Answer("GET /nodes/pve1/qemu/100/cloudinit", `[{"key":"ciuser","value":"lab","pending":"admin"},{"key":"sshkeys","value":"ssh-ed25519%20AAAA%20lab%40example.net"},{"key":"nameserver","value":"192.0.2.53","delete":1}]`)
	p.AnswerWhen("GET /nodes/pve1/qemu/100/cloudinit/dump", "type", "user", `"#cloud-config\nuser: lab\npassword: $5$madeup$hash\nchpasswd:\n  expire: False\n"`)
	p.Answer("PUT /nodes/pve1/qemu/100/cloudinit", `null`)
	p.Then("PUT /nodes/pve1/qemu/100/cloudinit", func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/qemu/100/cloudinit", `[{"key":"ciuser","value":"admin"}]`)
	})
	p.Answer("GET /nodes/pve1/qemu/900/config", `{"name":"base","template":1}`)
	s := session(t, p, writes)

	got := s.Call(t, "guest_cloudinit_get", map[string]any{"guest": "web", "show": "user"})
	settings := acctest.Rows(t, got["settings"], "settings")
	if len(settings) != 3 || settings[2]["setting"] != "sshkeys" || settings[2]["value"] != "ssh-ed25519 AAAA lab@example.net" || !acctest.BoolOf(settings[1]["removed"]) {
		t.Errorf("settings = %v", settings)
	}
	if waits := acctest.Strs(t, got["waiting"], "waiting"); !slices.Equal(waits, []string{"set ciuser to admin", "take away nameserver"}) {
		t.Errorf("waiting = %v", waits)
	}
	if file := acctest.Str(got["file"]); !strings.Contains(file, "password: (left out)") || strings.Contains(file, "madeup") {
		t.Errorf("the user file = %q", file)
	}

	if dry := s.Call(t, "guest_cloudinit_update", map[string]any{"guest": "web", "dry_run": true}); !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would set ciuser to admin", "would take away nameserver"}) || len(p.Requests("PUT /nodes/pve1/qemu/100/cloudinit")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}
	if done := s.Call(t, "guest_cloudinit_update", map[string]any{"guest": "web"}); len(acctest.Rows(t, done["settings"], "settings")) != 1 || !strings.Contains(acctest.Str(done["note"]), "reads the drive when it next starts") {
		t.Errorf("guest_cloudinit_update = %v", done)
	}
	if again := s.Call(t, "guest_cloudinit_update", map[string]any{"guest": "web"}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") || len(p.Requests("PUT /nodes/pve1/qemu/100/cloudinit")) != 1 {
		t.Errorf("making it again with nothing waiting = %v", again)
	}

	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"guest": "db"}, "101 (db) is a container, which has no cloud-init"},
		{map[string]any{"guest": "900"}, "has no cloud-init drive: guest_config_set adds one"},
		{map[string]any{"guest": "web", "show": "everything"}, `show "everything": PVE makes the files user, network, meta, vendor`},
	} {
		if msg := s.CallErr(t, "guest_cloudinit_get", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("guest_cloudinit_get %v = %q, want %q", c.args, msg, c.says)
		}
	}
}

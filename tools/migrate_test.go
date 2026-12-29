package tools

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// bothOnline is the made-up cluster with pve2 up, so a guest can move to it.
func bothOnline(t *testing.T) *pvetest.Server {
	t.Helper()

	p := cluster(t)
	p.Answer("GET /cluster/status", `[{"type":"cluster","name":"lab","nodes":2,"quorate":1},
		{"type":"node","name":"pve1","nodeid":1,"online":1,"local":1,"ip":"192.0.2.11"},
		{"type":"node","name":"pve2","nodeid":2,"online":1,"ip":"192.0.2.12"}]`)
	p.Answer("GET /cluster/config/join", joinInfo)

	return p
}

// A stopped guest is moved as it is, once PVE says it may go, and is followed to the node it ends on.
func TestAStoppedGuestIsMovedWhereItMayGo(t *testing.T) {
	t.Parallel()

	p := bothOnline(t)
	p.Answer("GET /nodes/pve1/lxc/101/migrate", `{"running":0,"allowed-nodes":["pve2"],"not-allowed-nodes":{}}`)
	upid := pvetest.UPID("pve1", "vzmigrate", "101", "root@pam", ago(time.Second))
	p.Answer("POST /nodes/pve1/lxc/101/migrate", `"`+upid+`"`)
	p.Answer("GET /nodes/pve1/tasks/"+upid+"/status", `{"status":"stopped","exitstatus":"OK","upid":"`+upid+`"}`)
	p.Answer("GET /nodes/pve1/tasks", `[]`)
	s := session(t, p, writes)

	dry := s.Call(t, "guest_migrate", map[string]any{"guest": "db", "node": "pve2", "dry_run": true})
	if !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would move 101 (db) from pve1 to pve2, stopped"}) || len(p.Requests("POST /nodes/pve1/lxc/101/migrate")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}
	if got := p.Last("GET /nodes/pve1/lxc/101/migrate"); got.Query.Get("target") != "pve2" {
		t.Errorf("PVE was asked about %v", got.Query)
	}

	p.Then("POST /nodes/pve1/lxc/101/migrate", func(pvetest.Request) {
		p.AnswerWhen("GET /cluster/resources", "type", "vm", `[{"id":"lxc/101","type":"lxc","vmid":101,"name":"db","node":"pve2","status":"stopped"}]`)
	})
	got := s.Call(t, "guest_migrate", map[string]any{"guest": "db", "node": "pve2"})
	if sent := p.Last("POST /nodes/pve1/lxc/101/migrate"); sent.Sent("target") != `"pve2"` || sent.Sent("restart") != "" {
		t.Errorf("moving it sent %s", sent.Body)
	}
	if got["node"] != "pve2" || !acctest.BoolOf(acctest.Object(t, got["task"], "task")["ok"]) || !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"began moving 101 (db) from pve1 to pve2, stopped"}) {
		t.Errorf("moving it = %v", got)
	}

	if again := s.Call(t, "guest_migrate", map[string]any{"guest": "db", "node": "pve2"}); !strings.Contains(acctest.Str(again["note"]), "already on pve2") {
		t.Errorf("moving it again = %v", again)
	}
}

// A running guest moves only as asked: a virtual machine with online, its disks copied when they are on the node alone, and a container with
// restart. Without them, or to a node it may not go to or that is down, it is refused saying why.
func TestARunningGuestMovesOnlyAsAsked(t *testing.T) {
	t.Parallel()

	p := bothOnline(t)
	p.Answer("GET /nodes/pve1/qemu/100/migrate", `{"running":1,"allowed_nodes":["pve2"],"not_allowed_nodes":{},"local_disks":[{"volid":"local-lvm:vm-100-disk-0","size":10737418240,"cdrom":0,"is_unused":0}],"local_resources":[]}`)
	upid := pvetest.UPID("pve1", "qmigrate", "100", "root@pam", ago(time.Second))
	p.Answer("POST /nodes/pve1/qemu/100/migrate", `"`+upid+`"`)
	p.Answer("GET /nodes/pve1/tasks/"+upid+"/status", `{"status":"running","upid":"`+upid+`"}`)
	s := session(t, p, writes)

	if msg := s.CallErr(t, "guest_migrate", map[string]any{"guest": "web", "node": "pve2"}); !strings.Contains(msg, "online moves it while it runs") {
		t.Errorf("a running machine without online = %q", msg)
	}
	got := s.Call(t, "guest_migrate", map[string]any{"guest": "web", "node": "pve2", "online": true, "wait": 1})
	if sent := p.Last("POST /nodes/pve1/qemu/100/migrate"); sent.Sent("online") != "true" || sent.Sent("with-local-disks") != "true" {
		t.Errorf("moving it sent %s", sent.Body)
	}
	if !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"began moving 100 (web) from pve1 to pve2, while it runs, copying its disks"}) || !strings.Contains(acctest.Str(got["note"]), "still running") {
		t.Errorf("moving it = %v", got)
	}

	p.Answer("GET /nodes/pve1/lxc/101/migrate", `{"running":1,"allowed-nodes":["pve2"]}`)
	if msg := s.CallErr(t, "guest_migrate", map[string]any{"guest": "db", "node": "pve2"}); !strings.Contains(msg, "restart shuts it down") {
		t.Errorf("a running container without restart = %q", msg)
	}

	p.Answer("GET /nodes/pve1/qemu/100/migrate", `{"running":0,"allowed_nodes":[],"not_allowed_nodes":{"pve2":{"unavailable_storages":["fast"]}}}`)
	if msg := s.CallErr(t, "guest_migrate", map[string]any{"guest": "web", "node": "pve2"}); !strings.Contains(msg, "storage pve2 does not have: fast") {
		t.Errorf("a machine whose storage the node lacks = %q", msg)
	}
	if msg := s.CallErr(t, "guest_migrate", map[string]any{"guest": "web", "node": "pve9"}); !strings.Contains(msg, "no node \"pve9\"") {
		t.Errorf("a node the cluster does not have = %q", msg)
	}

	down := cluster(t)
	down.Answer("GET /cluster/config/join", joinInfo)
	if msg := session(t, down, writes).CallErr(t, "guest_migrate", map[string]any{"guest": "db", "node": "pve2"}); !strings.Contains(msg, "pve2 is not online") {
		t.Errorf("a node that is down = %q", msg)
	}
}

// A guest is refused a move with each reason PVE gives, or saying PVE gives none, and a running container moves only by restarting.
func TestAMoveIsRefusedWithPVEsReasons(t *testing.T) {
	t.Parallel()

	p := bothOnline(t)
	s := session(t, p, writes)

	if msg := s.CallErr(t, "guest_migrate", map[string]any{"guest": "web", "node": " "}); !strings.Contains(msg, "node is required") {
		t.Errorf("no node = %q", msg)
	}
	for _, c := range []struct {
		guest, answer, says string
	}{
		{"web", `{"running":0,"allowed_nodes":[],"not_allowed_nodes":{}}`, "100 (web) may not move to pve2, and PVE does not say why"},
		{"web", `{"running":0,"allowed_nodes":[],"not_allowed_nodes":{"pve2":{"unavailable-resources":["gpu"],"blocking-ha-resources":[{"sid":"vm:100","cause":"resource-affinity"}]}}}`, "it uses hardware pve2 does not have: gpu; high availability resource vm:100 is in the way: resource-affinity"},
		{"web", `{"running":0,"allowed_nodes":["pve2"],"local_resources":["hostpci0"]}`, "it uses hardware of its node's own: hostpci0"},
		{"db", `{"running":0,"allowed-nodes":[],"not-allowed-nodes":{"pve2":{"blocking-ha-resources":[{"sid":"ct:101","cause":"node-affinity"}]}}}`, "high availability resource ct:101 is in the way: node-affinity"},
		{"web", `{"running":0,"allowed_nodes":[],"not_allowed_nodes":{"pve2":{"guest-identity-unsupported":{"version":"9.0.3","required-version":"9.1.0"}}}}`, "pve2 runs Proxmox VE 9.0.3, too old to keep the guest's identity: that needs 9.1.0"},
		{"db", `{"running":0,"allowed-nodes":[],"not-allowed-nodes":{"pve2":{"guest-identity-unsupported":{}}}}`, "pve2 runs Proxmox VE of a version, too old to keep the guest's identity: that needs a newer one"},
	} {
		kind := map[string]string{"web": "qemu/100", "db": "lxc/101"}[c.guest]
		p.Answer("GET /nodes/pve1/"+kind+"/migrate", c.answer)
		if msg := s.CallErr(t, "guest_migrate", map[string]any{"guest": c.guest, "node": "pve2"}); !strings.Contains(msg, c.says) {
			t.Errorf("%s = %q, want %q", c.answer, msg, c.says)
		}
	}

	p.Answer("GET /nodes/pve1/lxc/101/migrate", `{"running":1,"allowed-nodes":["pve2"]}`)
	if dry := s.Call(t, "guest_migrate", map[string]any{"guest": "db", "node": "pve2", "restart": true, "dry_run": true}); !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would move 101 (db) from pve1 to pve2, shutting it down and starting it again there"}) {
		t.Errorf("a dry run of moving a running container = %v", dry)
	}
	p.Answer("GET /nodes/pve1/qemu/100/migrate", `{"running":1,"allowed_nodes":["pve2"],"local_disks":[{"volid":"local:iso/x.iso","cdrom":1},{"volid":"local-lvm:vm-100-disk-9","is_unused":1}]}`)
	if dry := s.Call(t, "guest_migrate", map[string]any{"guest": "web", "node": "pve2", "online": true, "dry_run": true}); !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would move 100 (web) from pve1 to pve2, while it runs"}) {
		t.Errorf("a dry run of moving a running machine with no disk of its node's own = %v", dry)
	}

	upid := pvetest.UPID("pve1", "vzmigrate", "101", "root@pam", ago(time.Second))
	p.Answer("POST /nodes/pve1/lxc/101/migrate", `"`+upid+`"`)
	p.Answer("GET /nodes/pve1/tasks/"+upid+"/status", `{"status":"running","upid":"`+upid+`"}`)
	s.Call(t, "guest_migrate", map[string]any{"guest": "db", "node": "pve2", "restart": true, "wait": 1})
	if sent := p.Last("POST /nodes/pve1/lxc/101/migrate"); sent.Sent("restart") != "true" || sent.Sent("target") != `"pve2"` {
		t.Errorf("moving a running container sent %s", sent.Body)
	}
}

package tools

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// audited is the canned cluster with what the audits read beside it: the stopped container's setup, and every guest's snapshots.
func audited(t *testing.T) *pvetest.Server {
	t.Helper()

	p := cluster(t)
	withTasks(p)
	p.Answer("GET /nodes/pve1/lxc/101/config", `{"hostname":"db","onboot":1,"memory":512}`)
	p.Answer("GET /nodes/pve1/qemu/100/snapshot", `[{"name":"ancient","snaptime":1700000000},{"name":"current"}]`)
	p.Answer("GET /nodes/pve1/lxc/101/snapshot", `[{"name":"current"}]`)
	p.Answer("GET /nodes/pve1/qemu/900/snapshot", `[{"name":"current"}]`)
	p.Answer("GET /nodes/pve1/certificates/info", `[{"filename":"pve-ssl.pem","subject":"/CN=pve1.example.net","notafter":`+itoa(time.Now().Add(400*24*time.Hour).Unix())+`,"fingerprint":"AA:AA"}]`)
	p.Answer("GET /nodes/pve1/services", `[{"service":"pveproxy","state":"running","active-state":"active","unit-state":"enabled"},{"service":"corosync","state":"running","active-state":"active","unit-state":"enabled"}]`)
	p.Answer("GET /nodes/pve1/disks/list", `[{"devpath":"/dev/vda","size":34359738368,"type":"hdd","health":"UNKNOWN","used":"LVM","wearout":"N/A"}]`)
	p.Answer("GET /nodes/pve1/disks/zfs", `[]`)
	p.Answer("GET /nodes/pve1/apt/update", `[]`)
	p.Answer("GET /cluster/replication", `[]`)
	p.Answer("GET /access/users", `[{"userid":"root@pam","enable":1,"expire":0,"tokens":[{"tokenid":"mcp","privsep":0,"expire":0}]}]`)

	return p
}

// checks is every finding's check and what it is about, as "check name".
func checks(t *testing.T, got map[string]any) []string {
	t.Helper()

	findings := acctest.Rows(t, got["findings"], "findings")
	out := make([]string, 0, len(findings))
	for _, f := range findings {
		out = append(out, acctest.Str(f["check"])+" "+acctest.Str(f["name"]))
	}
	slices.Sort(out)

	return out
}

// Each audit finds what is wrong with the made-up cluster, and only that.
func TestEachAuditFindsWhatIsWrong(t *testing.T) {
	t.Parallel()

	s := session(t, audited(t), Options{})

	for _, c := range []struct {
		audit string
		args  map[string]any
		want  []string
	}{
		{"audit_nodes", nil, []string{"node_offline pve2", "root_full pve1"}},
		{"audit_nodes", map[string]any{"root_percent": 96}, []string{"node_offline pve2"}},
		{"audit_storage", nil, []string{"storage_full local-lvm", "storage_unreachable local", "storage_unreachable local-lvm"}},
		{"audit_backups", nil, []string{"backup_old 101", "backup_verify_failed pbs1:backup/vm/100/2026-12-20T02:00:00Z", "guest_no_backup 102", "job_disabled lab-weekly"}},
		{"audit_backups", map[string]any{"hours": 24 * 30}, []string{"backup_verify_failed pbs1:backup/vm/100/2026-12-20T02:00:00Z", "guest_no_backup 102", "job_disabled lab-weekly"}},
		{"audit_guests", nil, []string{"guest_locked 101", "onboot_stopped 101", "snapshot_old 100"}},
		{"audit_tasks", nil, []string{"backup_failed " + taskID(t, s, "vzdump", false), "task_long " + taskID(t, s, "imgcopy", false)}},
	} {
		got := s.Call(t, c.audit, c.args)
		if found := checks(t, got); !slices.Equal(found, c.want) {
			t.Errorf("%s %v found\n%v\nwant\n%v", c.audit, c.args, found, c.want)
		}
		if acctest.NumOr0(got["checked"]) == 0 {
			t.Errorf("%s checked nothing", c.audit)
		}
	}
}

// The node audit finds a certificate run out or near its end, a service of PVE's stopped, a disk failing or worn, a ZFS pool not well and updates
// waiting; the guest audit finds a replication job failing, but not one switched off.
func TestTheAuditsFindANodesHealthAndReplicationFailing(t *testing.T) {
	t.Parallel()

	p := audited(t)
	soon, gone := itoa(time.Now().Add(10*24*time.Hour).Unix()), itoa(time.Now().Add(-24*time.Hour).Unix())
	p.Answer("GET /nodes/pve1/certificates/info", `[{"filename":"pve-ssl.pem","subject":"/CN=pve1.example.net","notafter":`+soon+`,"fingerprint":"AA:AA"},{"filename":"pveproxy-ssl.pem","subject":"/CN=old.example.net","notafter":`+gone+`,"fingerprint":"BB:BB"}]`)
	p.Answer("GET /nodes/pve1/services", `[{"service":"pveproxy","state":"dead","active-state":"inactive","unit-state":"enabled"},{"service":"corosync","state":"running","active-state":"active","unit-state":"enabled"},{"service":"cron","state":"dead","active-state":"inactive","unit-state":"enabled"},{"service":"pve-ha-crm","state":"dead","active-state":"inactive","unit-state":"disabled"}]`)
	p.Answer("GET /nodes/pve1/disks/list", `[{"devpath":"/dev/sda","model":"Old","size":1,"type":"hdd","health":"FAILED","used":"LVM"},{"devpath":"/dev/sdb","model":"Tired","size":1,"type":"ssd","health":"PASSED","wearout":5},{"devpath":"/dev/sdc","model":"Fine","size":1,"type":"ssd","health":"OK","wearout":80}]`)
	p.Answer("GET /nodes/pve1/disks/zfs", `[{"name":"tank","size":1,"alloc":0,"free":1,"health":"DEGRADED","frag":0,"dedup":1}]`)
	p.Answer("GET /nodes/pve1/apt/update", `[{"Package":"pve-manager","OldVersion":"9.3.1","Version":"9.3.2","Title":"Proxmox VE","Origin":"Proxmox","Priority":"important"}]`)
	p.Answer("GET /cluster/replication", `[{"id":"100-0","guest":100,"target":"pve2","type":"local","jobnum":0},{"id":"101-0","guest":101,"target":"pve2","type":"local","jobnum":0,"disable":1}]`)
	p.Answer("GET /nodes/pve1/replication", `[{"id":"100-0","guest":100,"target":"pve2","type":"local","jobnum":0,"fail_count":3,"error":"no route to pve2","last_sync":1700000000},{"id":"101-0","guest":101,"target":"pve2","type":"local","jobnum":0,"fail_count":2,"error":"switched off"}]`)
	s := session(t, p, Options{})

	if found := checks(t, s.Call(t, "audit_nodes", nil)); !slices.Equal(found, []string{"certificate_expired pve1", "certificate_expiring pve1", "disk_failing pve1", "disk_worn pve1", "node_offline pve2", "pool_degraded pve1", "root_full pve1", "service_down pve1", "updates_waiting pve1"}) {
		t.Errorf("audit_nodes found %v", found)
	}
	if found := checks(t, s.Call(t, "audit_guests", nil)); !slices.Contains(found, "replication_failing 100") || slices.Contains(found, "replication_failing 101") {
		t.Errorf("audit_guests found %v", found)
	}
}

// The access audit finds a user or token run out or near its end and a user locked out, but not a user switched off.
func TestTheAccessAuditFindsWhoCannotSignIn(t *testing.T) {
	t.Parallel()

	p := audited(t)
	gone, soon, later := itoa(time.Now().Add(-24*time.Hour).Unix()), itoa(time.Now().Add(10*24*time.Hour).Unix()), itoa(time.Now().Add(90*24*time.Hour).Unix())
	p.Answer("GET /access/users", `[{"userid":"root@pam","enable":1,"expire":0,"tokens":[{"tokenid":"mcp","privsep":0,"expire":`+soon+`}]},
		{"userid":"alice@pve","enable":1,"expire":`+gone+`,"tokens":[]},
		{"userid":"bob@pve","enable":1,"expire":`+later+`,"totp-locked":1,"tokens":[{"tokenid":"ci","privsep":1,"expire":`+gone+`}]},
		{"userid":"old@pve","enable":0,"expire":`+gone+`,"tokens":[{"tokenid":"x","privsep":1,"expire":`+gone+`}]}]`)
	s := session(t, p, Options{})

	got := s.Call(t, "audit_access", nil)
	if found := checks(t, got); !slices.Equal(found, []string{"token_expired bob@pve!ci", "token_expiring root@pam!mcp", "user_expired alice@pve", "user_locked bob@pve"}) || acctest.NumOr0(got["checked"]) != 6 {
		t.Errorf("audit_access found %v, checked %v", found, got["checked"])
	}
	if found := checks(t, s.Call(t, "audit_access", map[string]any{"days": 120})); !slices.Contains(found, "user_expiring bob@pve") {
		t.Errorf("audit_access with 120 days found %v", found)
	}
}

// taskID is the id of the first task of a kind that task_list gives, the one that ended well or not.
func taskID(t *testing.T, s *acctest.Suite, kind string, ok bool) string {
	t.Helper()

	for _, row := range acctest.Rows(t, s.Call(t, "task_list", map[string]any{"type": kind})["tasks"], "tasks") {
		if row["type"] == kind && row["ok"] == ok {
			return acctest.Str(row["upid"])
		}
	}
	t.Fatalf("no %s task that ended ok=%v", kind, ok)

	return ""
}

// The storage audit says which a node cannot reach, critical where guests' disks are kept there, and a nearly full one critical past 95%.
func TestAStorageAuditSaysHowBadItIs(t *testing.T) {
	t.Parallel()

	got := session(t, audited(t), Options{}).Call(t, "audit_storage", nil)

	severity := map[string]string{}
	for _, f := range acctest.Rows(t, got["findings"], "findings") {
		severity[acctest.Str(f["check"])+" "+acctest.Str(f["name"])+" "+acctest.Str(f["node"])] = acctest.Str(f["severity"])
	}
	if severity["storage_full local-lvm pve1"] != critical || severity["storage_unreachable local-lvm pve2"] != critical || severity["storage_unreachable local pve2"] != warning {
		t.Errorf("severities = %v", severity)
	}
}

// audit_all runs every audit, names the audit of each finding, counts each by severity, and puts the gravest first.
func TestAuditAllRunsEveryAudit(t *testing.T) {
	t.Parallel()

	got := session(t, audited(t), Options{}).Call(t, "audit_all", nil)

	audits := acctest.Rows(t, got["audits"], "audits")
	names := make([]string, 0, len(audits))
	for _, a := range audits {
		names = append(names, acctest.Str(a["audit"]))
	}
	if !slices.Equal(names, []string{"audit_nodes", "audit_storage", "audit_backups", "audit_guests", "audit_tasks", "audit_access"}) {
		t.Errorf("audits = %v", names)
	}

	findings := acctest.Rows(t, got["findings"], "findings")
	if len(findings) != acctest.NumOr0(got["critical"])+acctest.NumOr0(got["warning"])+acctest.NumOr0(got["notice"]) || len(findings) != 14 {
		t.Errorf("%d findings, counted %v critical, %v warning, %v notice", len(findings), got["critical"], got["warning"], got["notice"])
	}
	for i, f := range findings {
		if f["audit"] == nil || !strings.HasPrefix(acctest.Str(f["audit"]), "audit_") {
			t.Errorf("finding %d names no audit: %v", i, f)
		}
		if i > 0 && slices.Index(severities, acctest.Str(f["severity"])) < slices.Index(severities, acctest.Str(findings[i-1]["severity"])) {
			t.Errorf("finding %d (%v) comes after a less grave one", i, f["severity"])
		}
	}
}

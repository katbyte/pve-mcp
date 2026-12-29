package tools

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// The cluster's log is read newest first, a schedule's next runs are told, and what a user may do is said by path.
func TestTheClusterLogSchedulesAndPermissionsAreRead(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	nowSeconds := time.Now().Unix()
	p.Answer("GET /cluster/log", `[{"uid":1,"time":`+itoa(nowSeconds-60)+`,"pri":6,"tag":"pvedaemon","node":"pve1","user":"root@pam","msg":"starting task"},{"uid":2,"time":`+itoa(nowSeconds)+`,"pri":3,"tag":"pve-ha-crm","node":"pve1","user":"root@pam","msg":"node pve2 is gone"}]`)
	p.Answer("GET /cluster/jobs/schedule-analyze", `[{"timestamp":`+itoa(nowSeconds+3600)+`,"utc":"x"},{"timestamp":`+itoa(nowSeconds+90000)+`,"utc":"y"}]`)
	p.Answer("GET /access/permissions", `{"/vms/100":{"VM.Audit":1,"VM.PowerMgmt":1},"/":{"Sys.Audit":1}}`)
	s := session(t, p, everything)

	log := acctest.Rows(t, s.Call(t, "cluster_log", map[string]any{"most": 5000})["entries"], "entries")
	if len(log) != 2 || log[0]["message"] != "node pve2 is gone" || log[0]["service"] != "pve-ha-crm" || p.Last("GET /cluster/log").Query.Get("max") != "1000" {
		t.Errorf("cluster_log = %v", log)
	}

	next := acctest.Strs(t, s.Call(t, "schedule_check", map[string]any{"schedule": "sat 03:00", "times": 2})["next"], "next")
	if q := p.Last("GET /cluster/jobs/schedule-analyze").Query; len(next) != 2 || q.Get("schedule") != "sat 03:00" || q.Get("iterations") != "2" {
		t.Errorf("schedule_check = %v, asked %v", next, q)
	}

	grants := acctest.Rows(t, s.Call(t, "user_permissions", map[string]any{"user": "carol@pve"})["grants"], "grants")
	if len(grants) != 2 || grants[0]["path"] != "/" || !slices.Equal(acctest.Strs(t, grants[1]["privileges"], "privileges"), []string{"VM.Audit", "VM.PowerMgmt"}) || p.Last("GET /access/permissions").Query.Get("userid") != "carol@pve" {
		t.Errorf("user_permissions = %v", grants)
	}
}

// A job that brings a realm in on a schedule is made, changed with its schedule always sent, and removed; one for a realm with no server is refused.
func TestRealmSyncJobsAreMadeChangedAndRemoved(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	p.Answer("GET /cluster/jobs/realm-sync", `[]`)
	p.Answer("POST /cluster/jobs/realm-sync/nightly-corp", `null`)
	p.Then("POST /cluster/jobs/realm-sync/nightly-corp", func(pvetest.Request) {
		p.Answer("GET /cluster/jobs/realm-sync", `[{"id":"nightly-corp","realm":"corp","schedule":"daily","scope":"users","remove-vanished":"acl;entry","enabled":1,"next-run":`+itoa(time.Now().Unix()+3600)+`}]`)
	})
	p.Answer("PUT /cluster/jobs/realm-sync/nightly-corp", `null`)
	p.Answer("DELETE /cluster/jobs/realm-sync/nightly-corp", `null`)
	s := session(t, p, everything)

	made := s.Call(t, "realm_sync_job_create", map[string]any{"id": "nightly-corp", "realm": "corp", "schedule": "daily", "scope": "users", "remove_vanished": []any{"acl", "entry"}})
	if sent := sentAs(p.Last("POST /cluster/jobs/realm-sync/nightly-corp"), "realm", "schedule", "scope", "remove-vanished", "enabled"); sent["remove-vanished"] != `"acl;entry"` || sent["enabled"] != `"1"` {
		t.Errorf("making the job sent %v", sent)
	}
	if job := acctest.Object(t, made["job"], "job"); !slices.Equal(acctest.Strs(t, job["remove_vanished"], "remove_vanished"), []string{"acl", "entry"}) || job["next_run"] == nil {
		t.Errorf("realm_sync_job_create = %v", made)
	}
	if jobs := acctest.Rows(t, s.Call(t, "realm_sync_job_list", nil)["jobs"], "jobs"); len(jobs) != 1 || jobs[0]["id"] != "nightly-corp" || jobs[0]["realm"] != "corp" {
		t.Errorf("realm_sync_job_list = %v", jobs)
	}
	if again := s.Call(t, "realm_sync_job_create", map[string]any{"id": "nightly-corp", "realm": "corp", "schedule": "daily"}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") {
		t.Errorf("the same again = %v", again)
	}
	if msg := s.CallErr(t, "realm_sync_job_create", map[string]any{"id": "nightly-pve", "realm": "pve", "schedule": "daily"}); !strings.Contains(msg, "only an LDAP or Active Directory one") {
		t.Errorf("a realm with no server = %q", msg)
	}

	if got := s.Call(t, "realm_sync_job_update", map[string]any{"id": "nightly-corp", "settings": map[string]any{"scope": "both"}}); !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"set scope from users to both"}) {
		t.Errorf("realm_sync_job_update = %v", got)
	}
	if sent := sentAs(p.Last("PUT /cluster/jobs/realm-sync/nightly-corp"), "scope", "schedule"); sent["schedule"] != `"daily"` {
		t.Errorf("changing it sent %v", sent)
	}
	if msg := s.CallErr(t, "realm_sync_job_update", map[string]any{"id": "nightly-corp", "settings": map[string]any{"realm": "pve"}}); !strings.Contains(msg, "a job's realm does not change") {
		t.Errorf("changing its realm = %q", msg)
	}

	if got := s.Call(t, "realm_sync_job_delete", map[string]any{"id": "nightly-corp", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("realm_sync_job_delete = %v", got)
	}
}

// Realm sync jobs and schedules are refused what PVE would refuse, left alone when already as asked, and only described on a dry run or without
// confirm.
func TestRealmSyncJobsAreRefusedLeftAloneOrOnlyDescribed(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	p.Answer("GET /cluster/jobs/realm-sync", `[{"id":"nightly-corp","realm":"corp","schedule":"daily","scope":"users","enabled":1,"digest":"j1"}]`)
	s := session(t, p, everything)

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"schedule_check", map[string]any{"schedule": " "}, "schedule is required"},
		{"realm_sync_job_create", map[string]any{"id": "1bad", "realm": "corp", "schedule": "daily"}, `"1bad" is not a name PVE takes for a job`},
		{"realm_sync_job_create", map[string]any{"id": "nightly-corp", "realm": "corp", "schedule": "weekly"}, "there is a realm sync job nightly-corp already, for corp at daily: realm_sync_job_update changes it"},
		{"realm_sync_job_update", map[string]any{"id": "nope", "settings": map[string]any{"scope": "both"}}, "there is no realm sync job nope"},
		{"realm_sync_job_delete", map[string]any{"id": "nope", "confirm": true}, "there is no realm sync job nope"},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}

	if got := s.Call(t, "realm_sync_job_update", map[string]any{"id": "nightly-corp", "settings": map[string]any{"scope": "users"}}); !strings.Contains(acctest.Str(got["note"]), "nothing needed doing: the job nightly-corp is already as asked") {
		t.Errorf("a job already as asked = %v", got)
	}
	if got := s.Call(t, "realm_sync_job_delete", map[string]any{"id": "nightly-corp"}); acctest.Str(got["note"]) != "nothing was removed: confirm removes it" {
		t.Errorf("without confirm = %v", got)
	}

	made := s.Call(t, "realm_sync_job_create", map[string]any{"id": "weekly-corp", "realm": "corp", "schedule": "sun 02:00", "enable_new": false, "comment": "the staff", "dry_run": true})
	if changes := acctest.Strs(t, made["changes"], "changes"); !slices.Equal(changes, []string{"would make the job weekly-corp, bringing corp in at sun 02:00"}) {
		t.Errorf("a dry run of making one = %v", made)
	}
	if got := s.Call(t, "realm_sync_job_update", map[string]any{"id": "nightly-corp", "settings": map[string]any{"scope": "both"}, "dry_run": true}); !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"would set scope from users to both"}) {
		t.Errorf("a dry run of changing one = %v", got)
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}
}

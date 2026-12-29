//go:build acceptance

package tools_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// Each audit runs against the PVE as the tests leave it, and finds what is known to be wrong with it: the pool's job is disabled, and db is set to
// start with its node and is stopped. audit_all runs them all and counts what each found.
//
//nolint:paralleltest // the tests share one PVE
func TestTheAuditsFindWhatIsKnownToBeWrong(t *testing.T) {
	found := map[string]bool{}
	for _, audit := range []string{"audit_nodes", "audit_storage", "audit_backups", "audit_guests", "audit_tasks", "audit_access"} {
		got := suite.Call(t, audit, nil)
		if acctest.NumOr0(got["checked"]) == 0 {
			t.Errorf("%s checked nothing", audit)
		}
		for _, f := range acctest.Rows(t, got["findings"], "findings") {
			found[acctest.Str(f["check"])+" "+acctest.Str(f["name"])] = true
		}
	}
	for _, want := range []string{"job_disabled " + layout.PoolJob, "onboot_stopped 101"} {
		if !found[want] {
			t.Errorf("no %s among %v", want, found)
		}
	}
	for finding := range found {
		check, _, _ := strings.Cut(finding, " ")
		if slices.Contains([]string{"node_offline", "storage_unreachable", "not_quorate", "guest_never_backed_up", "storage_full", "certificate_expired", "service_down", "disk_failing", "pool_degraded", "replication_failing"}, check) {
			t.Errorf("a finding the PVE does not warrant: %s", finding)
		}
	}

	all := suite.Call(t, "audit_all", nil)
	if audits := acctest.Rows(t, all["audits"], "audits"); len(audits) != 6 {
		t.Errorf("audit_all ran %v", audits)
	}
	if findings := acctest.Rows(t, all["findings"], "findings"); len(findings) != len(found) && acctest.NumOr0(all["total"]) != len(found) {
		t.Errorf("audit_all found %d, and the audits one by one %d", acctest.NumOr0(all["total"]), len(found))
	}
}

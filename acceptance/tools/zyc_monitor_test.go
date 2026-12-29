//go:build acceptance

package tools_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
)

// Metric servers are added paused, as PVE tries to reach one that is not, with an InfluxDB token from a file, changed and removed.
//
//nolint:paralleltest // the tests share one PVE
func TestMetricServersAreAddedAndRemoved(t *testing.T) {
	removeLater(t, "metric_server_delete", map[string]any{"id": "lab-graphite", "confirm": true}, "there is no metric server")
	removeLater(t, "metric_server_delete", map[string]any{"id": "lab-influx", "confirm": true}, "there is no metric server")

	suite.Call(t, "metric_server_create", map[string]any{"id": "lab-graphite", "type": "graphite", "server": "192.0.2.40", "port": 2003, "settings": map[string]any{"disable": "1"}})
	influx := suite.Call(t, "metric_server_create", map[string]any{"id": "lab-influx", "type": "influxdb", "server": "192.0.2.41", "port": 8086, "settings": map[string]any{"disable": "1", "influxdbproto": "https", "organization": "lab", "bucket": "pve"}, "token_file": secretFile(t, "influx-lab-token-44")})
	if s := acctest.Object(t, influx["server"], "server"); acctest.BoolOf(s["enabled"]) || acctest.Object(t, s["settings"], "settings")["bucket"] != "pve" {
		t.Errorf("metric_server_create = %v", influx)
	}
	if out := suite.Call(t, "metric_server_update", map[string]any{"id": "lab-graphite", "settings": map[string]any{"path": "lab"}}); acctest.Object(t, acctest.Object(t, out["server"], "server")["settings"], "settings")["path"] != "lab" {
		t.Errorf("metric_server_update = %v", out)
	}
	if servers := acctest.Rows(t, suite.Call(t, "metric_server_list", nil)["servers"], "servers"); len(servers) != 2 {
		t.Errorf("metric_server_list = %v", servers)
	}
	for _, id := range []string{"lab-graphite", "lab-influx"} {
		if gone := suite.Call(t, "metric_server_delete", map[string]any{"id": id, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
			t.Errorf("removing %s = %v", id, gone)
		}
	}
}

// Notifications are sent to a new mail target, tested, and to a webhook with secrets from files, by a matcher for backups' errors; all are changed
// and removed, and PVE's own target is never.
//
//nolint:paralleltest // the tests share one PVE
func TestNotificationsAreRoutedTestedAndRemoved(t *testing.T) {
	removeLater(t, "notification_target_delete", map[string]any{"name": "lab-mail", "confirm": true}, "there is no notification target")
	removeLater(t, "notification_target_delete", map[string]any{"name": "lab-hook", "confirm": true}, "there is no notification target")
	removeLater(t, "notification_matcher_delete", map[string]any{"name": "lab-backups", "confirm": true}, "there is no notification matcher")

	mail := suite.Call(t, "notification_target_create", map[string]any{"name": "lab-mail", "type": "sendmail", "settings": map[string]any{"mailto": "ops@example.net;dev@example.net", "comment": "made by the live tests"}})
	if s := acctest.Object(t, acctest.Object(t, mail["target"], "target")["settings"], "settings"); s["mailto"] != "ops@example.net;dev@example.net" {
		t.Errorf("notification_target_create = %v", mail)
	}
	suite.Call(t, "notification_target_update", map[string]any{"name": "lab-mail", "settings": map[string]any{"author": "the lab's PVE"}})
	suite.Call(t, "notification_target_test", map[string]any{"name": "lab-mail"})

	suite.Call(t, "notification_target_create", map[string]any{"name": "lab-hook", "type": "webhook", "settings": map[string]any{"url": "https://hooks.example.net/pve", "method": "post"}, "secret_files": map[string]any{"token": secretFile(t, "hook-lab-secret-45")}})
	hook := suite.Call(t, "notification_target_update", map[string]any{"name": "lab-hook", "secret_files": map[string]any{"extra": secretFile(t, "hook-lab-secret-46")}})
	if s := acctest.Str(acctest.Object(t, acctest.Object(t, hook["target"], "target")["settings"], "settings")["secret"]); !strings.Contains(s, "token") || !strings.Contains(s, "extra") {
		t.Errorf("a secret added keeps the other: %v", hook)
	}
	if targets := acctest.Rows(t, suite.Call(t, "notification_target_list", nil)["targets"], "targets"); !slices.ContainsFunc(targets, func(t map[string]any) bool { return acctest.BoolOf(t["built_in"]) }) {
		t.Errorf("notification_target_list = %v, want PVE's own", targets)
	}

	suite.Call(t, "notification_matcher_create", map[string]any{"name": "lab-backups", "targets": []any{"lab-mail", "lab-hook"}, "fields": []any{"exact:type=vzdump"}, "severities": []any{"error"}})
	if out := suite.Call(t, "notification_matcher_update", map[string]any{"name": "lab-backups", "settings": map[string]any{"match-severity": "error;warning"}}); !slices.Equal(acctest.Strs(t, acctest.Object(t, out["matcher"], "matcher")["severities"], "severities"), []string{"error", "warning"}) {
		t.Errorf("notification_matcher_update = %v", out)
	}
	if matchers := acctest.Rows(t, suite.Call(t, "notification_matcher_list", nil)["matchers"], "matchers"); len(matchers) < 2 {
		t.Errorf("notification_matcher_list = %v", matchers)
	}

	if _, err := suite.Invoke("notification_target_delete", map[string]any{"name": "mail-to-root", "confirm": true}); err == nil || !strings.Contains(err.Error(), "never removed") {
		t.Errorf("removing PVE's own = %v", err)
	}
	for tool, name := range map[string]string{"notification_matcher_delete": "lab-backups"} {
		if gone := suite.Call(t, tool, map[string]any{"name": name, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
			t.Errorf("%s = %v", tool, gone)
		}
	}
	for _, name := range []string{"lab-hook", "lab-mail"} {
		if gone := suite.Call(t, "notification_target_delete", map[string]any{"name": name, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
			t.Errorf("removing %s = %v", name, gone)
		}
	}
}

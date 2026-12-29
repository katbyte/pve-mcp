package tools

import (
	"encoding/base64"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// Replication jobs are listed with how they last ran, made once for a guest and node with the next free number, changed, run now and removed.
func TestReplicationJobsAreMadeRunAndRemoved(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/replication", `[{"id":"100-0","type":"local","guest":100,"target":"pve2","schedule":"*/30","jobnum":0}]`)
	p.Answer("GET /cluster/replication/100-0", `{"id":"100-0","type":"local","guest":100,"target":"pve2","schedule":"*/30","digest":"j1"}`)
	p.Answer("GET /nodes/pve1/replication", `[{"id":"100-0","guest":100,"last_sync":`+itoa(ago(10*time.Minute))+`,"next_sync":`+itoa(ago(-20*time.Minute))+`,"duration":3.5,"fail_count":0}]`)
	p.Answer("GET /nodes/pve1/replication/100-0/status", `{"id":"100-0","last_try":`+itoa(ago(10*time.Minute))+`,"pid":0}`)
	for _, call := range []string{"POST /cluster/replication", "PUT /cluster/replication/100-0", "DELETE /cluster/replication/100-0"} {
		p.Answer(call, `null`)
	}
	p.Answer("POST /nodes/pve1/replication/100-0/schedule_now", `"100-0"`)
	p.Then("POST /nodes/pve1/replication/100-0/schedule_now", func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/replication/100-0/status", `{"id":"100-0","last_try":`+itoa(time.Now().Unix()+1)+`,"pid":0}`)
	})
	p.Then("POST /cluster/replication", func(pvetest.Request) {
		p.Answer("GET /cluster/replication", `[{"id":"100-0","type":"local","guest":100,"target":"pve2"},{"id":"101-0","type":"local","guest":101,"target":"pve2"}]`)
	})
	s := session(t, p, everything)

	jobs := acctest.Rows(t, s.Call(t, "replication_list", nil)["jobs"], "jobs")
	if len(jobs) != 1 || jobs[0]["name"] != "web" || jobs[0]["source"] != "pve1" || jobs[0]["schedule"] != "*/30" || jobs[0]["last_sync"] == nil || jobs[0]["seconds"] != 3.5 {
		t.Fatalf("replication_list = %v", jobs)
	}
	// the log is asked of the node the guest is on, and given in its order
	p.Answer("GET /nodes/pve1/replication/100-0/log", `[{"n":2,"t":"2026-12-28 10:00:02 100-0: end replication job"},{"n":1,"t":"2026-12-28 10:00:00 100-0: start replication job"}]`)
	if log := acctest.Strs(t, s.Call(t, "replication_list", map[string]any{"log": "100-0"})["log"], "log"); len(log) != 2 || !strings.HasSuffix(log[0], "start replication job") {
		t.Errorf("the log = %v", log)
	}
	if msg := s.CallErr(t, "replication_list", map[string]any{"log": "100-9"}); !strings.Contains(msg, `no replication job "100-9"`) {
		t.Errorf("a job not there = %q", msg)
	}

	s.Call(t, "replication_create", map[string]any{"guest": "db", "target": "pve2", "rate": "50"})
	if sent := sentAs(p.Last("POST /cluster/replication"), "id", "type", "target", "rate", "schedule"); sent["id"] != `"101-0"` || sent["type"] != `"local"` || sent["rate"] != `"50"` || sent["schedule"] != "" {
		t.Errorf("replication_create sent %v", sent)
	}
	if again := s.Call(t, "replication_create", map[string]any{"guest": "web", "target": "pve2"}); !strings.Contains(acctest.Str(again["note"]), "copies 100 (web) to pve2 already") {
		t.Errorf("a job there already = %v", again)
	}
	if msg := s.CallErr(t, "replication_create", map[string]any{"guest": "web", "target": "pve1"}); !strings.Contains(msg, "is on pve1 already") {
		t.Errorf("a job to the guest's own node = %q", msg)
	}

	s.Call(t, "replication_update", map[string]any{"job": "100-0", "settings": map[string]any{"schedule": "*/15"}})
	if sent := sentAs(p.Last("PUT /cluster/replication/100-0"), "schedule", "digest"); sent["schedule"] != `"*/15"` || sent["digest"] != `"j1"` {
		t.Errorf("replication_update sent %v", sent)
	}

	if ran := s.Call(t, "replication_run", map[string]any{"job": "100-0", "wait": 5}); ran["note"] != nil || len(acctest.Strs(t, ran["changes"], "changes")) != 1 {
		t.Errorf("replication_run = %v", ran)
	}

	if asked := s.Call(t, "replication_delete", map[string]any{"job": "100-0"}); len(acctest.Strs(t, asked["would_go"], "would_go")) != 2 {
		t.Errorf("without confirm = %v", asked)
	}
	s.Call(t, "replication_delete", map[string]any{"job": "100-0", "keep": true, "confirm": true})
	if p.Last("DELETE /cluster/replication/100-0").Query.Get("keep") != "1" {
		t.Errorf("replication_delete sent %v", p.Last("DELETE /cluster/replication/100-0").Query)
	}
}

// Metric servers are listed without their tokens, made with a token from a file, changed by what differs, and removed.
func TestMetricServersAreMadeChangedAndRemoved(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/metrics/server", `[{"id":"graf","type":"graphite","server":"192.0.2.40","port":2003,"disable":0}]`)
	p.Answer("GET /cluster/metrics/server/graf", `{"type":"graphite","server":"192.0.2.40","port":2003,"path":"proxmox","digest":"m1"}`)
	for _, call := range []string{"POST /cluster/metrics/server/influx", "PUT /cluster/metrics/server/graf", "DELETE /cluster/metrics/server/graf"} {
		p.Answer(call, `null`)
	}
	p.Then("POST /cluster/metrics/server/influx", func(pvetest.Request) {
		p.Answer("GET /cluster/metrics/server", `[{"id":"graf","type":"graphite"},{"id":"influx","type":"influxdb"}]`)
		p.Answer("GET /cluster/metrics/server/influx", `{"type":"influxdb","server":"192.0.2.41","port":8086,"influxdbproto":"https","digest":"m2"}`)
	})
	s := session(t, p, everything)

	if servers := acctest.Rows(t, s.Call(t, "metric_server_list", nil)["servers"], "servers"); len(servers) != 1 || acctest.Num(t, servers[0]["port"], "port") != 2003 || acctest.Object(t, servers[0]["settings"], "settings")["path"] != "proxmox" {
		t.Errorf("metric_server_list = %v", servers)
	}

	made := s.Call(t, "metric_server_create", map[string]any{"id": "influx", "type": "influxdb", "server": "192.0.2.41", "port": 8086, "settings": map[string]any{"influxdbproto": "https"}, "token_file": secretIn(t, "t0ken")})
	if sent := sentAs(p.Last("POST /cluster/metrics/server/influx"), "type", "port", "influxdbproto", "token"); sent["port"] != `"8086"` || sent["token"] != `"t0ken"` || sent["influxdbproto"] != `"https"` {
		t.Errorf("metric_server_create sent %v", sent)
	}
	if strings.Contains(acctest.Str(made["changes"]), "t0ken") || acctest.Object(t, made["server"], "server")["type"] != "influxdb" {
		t.Errorf("metric_server_create = %v", made)
	}

	s.Call(t, "metric_server_update", map[string]any{"id": "graf", "settings": map[string]any{"port": "2004", "server": "192.0.2.40"}})
	if sent := sentAs(p.Last("PUT /cluster/metrics/server/graf"), "port", "server", "digest"); sent["port"] != `"2004"` || sent["server"] != `"192.0.2.40"` || sent["digest"] != `"m1"` {
		t.Errorf("metric_server_update sent %v", sent)
	}
	if got := s.Call(t, "metric_server_delete", map[string]any{"id": "graf", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("metric_server_delete = %v", got)
	}
}

// notifyCluster is the canned cluster's notifications: PVE's own mail to root, a webhook, and a matcher sending backups' warnings to it.
func notifyCluster(t *testing.T) *pvetest.Server {
	t.Helper()

	p := cluster(t)
	p.Answer("GET /cluster/notifications/targets", `[{"name":"mail-to-root","type":"sendmail","origin":"builtin"},{"name":"ops-hook","type":"webhook","origin":"user-created"}]`)
	p.Answer("GET /cluster/notifications/endpoints/sendmail/mail-to-root", `{"name":"mail-to-root","mailto-user":["root@pam"],"origin":"builtin","digest":"n1"}`)
	p.Answer("GET /cluster/notifications/endpoints/webhook/ops-hook", `{"name":"ops-hook","url":"https://hooks.example.net/pve","method":"post","secret":[{"name":"token"}],"digest":"n2"}`)
	p.Answer("GET /cluster/notifications/matchers", `[{"name":"default-matcher","target":["mail-to-root"],"origin":"builtin"},{"name":"backups","target":["ops-hook"],"match-field":["exact:type=vzdump"],"match-severity":["error","warning"],"mode":"all"}]`)
	p.Answer("GET /cluster/notifications/matchers/backups", `{"name":"backups","target":["ops-hook"],"match-field":["exact:type=vzdump"],"match-severity":["error","warning"],"digest":"x1"}`)

	return p
}

// Notification targets are listed without their secrets, made with a list sent as a list and a password from a file, given secrets that keep the
// others, tested, and removed unless PVE's own.
func TestNotificationTargetsAreMadeTestedAndRemoved(t *testing.T) {
	t.Parallel()

	p := notifyCluster(t)
	for _, call := range []string{"POST /cluster/notifications/endpoints/smtp", "PUT /cluster/notifications/endpoints/webhook/ops-hook", "POST /cluster/notifications/targets/mail-to-root/test", "DELETE /cluster/notifications/endpoints/webhook/ops-hook"} {
		p.Answer(call, `null`)
	}
	p.Then("POST /cluster/notifications/endpoints/smtp", func(pvetest.Request) {
		p.Answer("GET /cluster/notifications/targets", `[{"name":"mail-to-root","type":"sendmail","origin":"builtin"},{"name":"ops-hook","type":"webhook"},{"name":"relay","type":"smtp"}]`)
		p.Answer("GET /cluster/notifications/endpoints/smtp/relay", `{"name":"relay","server":"192.0.2.25","mailto":["ops@example.net"],"digest":"n3"}`)
	})
	s := session(t, p, everything)

	targets := acctest.Rows(t, s.Call(t, "notification_target_list", nil)["targets"], "targets")
	if len(targets) != 2 || !acctest.BoolOf(targets[0]["built_in"]) || acctest.Object(t, targets[1]["settings"], "settings")["secret"] != "name=token" {
		t.Fatalf("notification_target_list = %v", targets)
	}

	s.Call(t, "notification_target_create", map[string]any{"name": "relay", "type": "smtp", "settings": map[string]any{"server": "192.0.2.25", "from-address": "pve@example.net", "mailto": "ops@example.net;dev@example.net"}, "secret_file": secretIn(t, "m4il")})
	if sent := sentAs(p.Last("POST /cluster/notifications/endpoints/smtp"), "name", "mailto", "password"); sent["mailto"] != `["ops@example.net","dev@example.net"]` || sent["password"] != `"m4il"` {
		t.Errorf("notification_target_create sent %v", sent)
	}
	if msg := s.CallErr(t, "notification_target_create", map[string]any{"name": "g", "type": "gotify", "settings": map[string]any{"token": "x"}}); !strings.Contains(msg, "a secret: put it in a file") {
		t.Errorf("a token in settings = %q", msg)
	}

	s.Call(t, "notification_target_update", map[string]any{"name": "ops-hook", "secret_files": map[string]any{"extra": secretIn(t, "s3")}})
	want := `["name=extra,value=` + base64.StdEncoding.EncodeToString([]byte("s3")) + `","name=token"]`
	if sent := sentAs(p.Last("PUT /cluster/notifications/endpoints/webhook/ops-hook"), "secret", "digest"); sent["secret"] != want || sent["digest"] != `"n2"` {
		t.Errorf("notification_target_update sent %v", sent)
	}

	if got := s.Call(t, "notification_target_test", map[string]any{"name": "mail-to-root"}); len(acctest.Strs(t, got["changes"], "changes")) != 1 || len(p.Requests("POST /cluster/notifications/targets/mail-to-root/test")) != 1 {
		t.Errorf("notification_target_test = %v", got)
	}

	if msg := s.CallErr(t, "notification_target_delete", map[string]any{"name": "mail-to-root", "confirm": true}); !strings.Contains(msg, "never removed") {
		t.Errorf("removing PVE's own = %q", msg)
	}
}

// Matchers are made with their lists sent as lists and only to targets there are, changed by what differs, and removed unless PVE's own.
func TestNotificationMatchersAreMadeChangedAndRemoved(t *testing.T) {
	t.Parallel()

	p := notifyCluster(t)
	for _, call := range []string{"POST /cluster/notifications/matchers", "PUT /cluster/notifications/matchers/backups", "DELETE /cluster/notifications/matchers/backups", "DELETE /cluster/notifications/endpoints/webhook/ops-hook"} {
		p.Answer(call, `null`)
	}
	p.Then("POST /cluster/notifications/matchers", func(pvetest.Request) {
		p.Answer("GET /cluster/notifications/matchers", `[{"name":"errors","target":["mail-to-root"],"match-severity":["error"]}]`)
	})
	s := session(t, p, everything)

	if asked := s.Call(t, "notification_target_delete", map[string]any{"name": "ops-hook"}); !slices.Contains(acctest.Strs(t, asked["would_go"], "would_go"), "what the matcher backups sends there") {
		t.Errorf("removing a target a matcher names = %v", asked)
	}
	if matchers := acctest.Rows(t, s.Call(t, "notification_matcher_list", nil)["matchers"], "matchers"); len(matchers) != 2 || !slices.Equal(acctest.Strs(t, matchers[0]["severities"], "severities"), []string{"error", "warning"}) {
		t.Errorf("notification_matcher_list = %v", matchers)
	}

	s.Call(t, "notification_matcher_update", map[string]any{"name": "backups", "settings": map[string]any{"match-severity": "error", "target": "ops-hook"}})
	if sent := sentAs(p.Last("PUT /cluster/notifications/matchers/backups"), "match-severity", "target", "digest"); sent["match-severity"] != `["error"]` || sent["target"] != "" || sent["digest"] != `"x1"` {
		t.Errorf("notification_matcher_update sent %v", sent)
	}

	if msg := s.CallErr(t, "notification_matcher_create", map[string]any{"name": "x", "targets": []any{"nowhere"}}); !strings.Contains(msg, `there is no notification target "nowhere"`) {
		t.Errorf("a target there is none of = %q", msg)
	}
	if msg := s.CallErr(t, "notification_matcher_delete", map[string]any{"name": "default-matcher", "confirm": true}); !strings.Contains(msg, "never removed") {
		t.Errorf("removing PVE's own = %q", msg)
	}
	if got := s.Call(t, "notification_matcher_delete", map[string]any{"name": "backups", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("notification_matcher_delete = %v", got)
	}

	s.Call(t, "notification_matcher_create", map[string]any{"name": "errors", "targets": []any{"mail-to-root"}, "severities": []any{"error"}})
	if sent := sentAs(p.Last("POST /cluster/notifications/matchers"), "target", "match-severity"); sent["target"] != `["mail-to-root"]` || sent["match-severity"] != `["error"]` {
		t.Errorf("notification_matcher_create sent %v", sent)
	}
}

// Metric servers, notification targets and matchers are refused what PVE would refuse, left alone when already there or as asked, and only described
// on a dry run or without confirm; a webhook's secrets are read from their files.
func TestMetricsAndNotificationsAreRefusedLeftAloneOrOnlyDescribed(t *testing.T) {
	t.Parallel()

	p := notifyCluster(t)
	p.Answer("GET /cluster/metrics/server", `[{"id":"graf","type":"graphite","server":"192.0.2.40","port":2003}]`)
	p.Answer("GET /cluster/metrics/server/graf", `{"type":"graphite","server":"192.0.2.40","port":2003,"path":"proxmox","digest":"m1"}`)
	p.Answer("DELETE /cluster/notifications/endpoints/webhook/ops-hook", `null`)
	s := session(t, p, everything)
	token := secretIn(t, "t0ken")

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"metric_server_create", map[string]any{"id": "x", "type": "prometheus", "server": "192.0.2.42", "port": 9090}, `type "prometheus" is not graphite, influxdb or opentelemetry`},
		{"metric_server_create", map[string]any{"id": "x", "type": "influxdb", "server": "192.0.2.42", "port": 8086, "token_file": filepath.Join(t.TempDir(), "none")}, "none"},
		{"metric_server_update", map[string]any{"id": "graf"}, "give settings to set, remove to take away, or token_file"},
		{"metric_server_update", map[string]any{"id": "graf", "token_file": filepath.Join(t.TempDir(), "none")}, "none"},
		{"notification_target_create", map[string]any{"name": "x", "type": "pager", "settings": map[string]any{}}, `type "pager" is not sendmail, smtp, gotify or webhook`},
		{"notification_target_create", map[string]any{"name": "x", "type": "gotify", "settings": map[string]any{"server": "https://gotify.example.net"}, "secret_file": filepath.Join(t.TempDir(), "none")}, "none"},
		{"notification_target_update", map[string]any{"name": "nope", "settings": map[string]any{"comment": "x"}}, `there is no notification target "nope"`},
		{"notification_target_update", map[string]any{"name": "ops-hook"}, "give settings to set, remove to take away, or a secret file"},
		{"notification_target_update", map[string]any{"name": "mail-to-root", "secret_file": filepath.Join(t.TempDir(), "none")}, "none"},
		{"notification_matcher_create", map[string]any{"name": "x", "targets": []any{}}, "give targets: where what it matches goes"},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"metric_server_create", map[string]any{"id": "graf", "type": "graphite", "server": "192.0.2.40", "port": 2003}, "nothing needed doing: there is a metric server graf already"},
		{"metric_server_update", map[string]any{"id": "graf", "settings": map[string]any{"path": "proxmox"}}, "nothing needed doing: the metric server graf is already as asked"},
		{"metric_server_delete", map[string]any{"id": "graf"}, "nothing was removed: confirm removes it"},
		{"notification_target_create", map[string]any{"name": "ops-hook", "type": "webhook", "settings": map[string]any{}}, "nothing needed doing: there is a notification target ops-hook already"},
		{"notification_target_update", map[string]any{"name": "ops-hook", "settings": map[string]any{"method": "post"}}, "nothing needed doing: the notification target ops-hook is already as asked"},
		{"notification_matcher_create", map[string]any{"name": "backups", "targets": []any{"ops-hook"}}, "nothing needed doing: there is a notification matcher backups already"},
		{"notification_matcher_delete", map[string]any{"name": "backups"}, "nothing was removed: confirm removes it"},
	} {
		if got := s.Call(t, c.tool, c.args); !strings.Contains(acctest.Str(got["note"]), c.says) {
			t.Errorf("%s %v = %v, want %q", c.tool, c.args, got, c.says)
		}
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		said string
	}{
		{"metric_server_create", map[string]any{"id": "influx", "type": "influxdb", "server": "192.0.2.41", "port": 8086, "token_file": token, "dry_run": true}, "influx"},
		{"metric_server_update", map[string]any{"id": "graf", "token_file": token, "dry_run": true}, "token"},
		{"notification_target_create", map[string]any{"name": "hook2", "type": "webhook", "settings": map[string]any{"url": "https://hooks.example.net/two", "method": "post"}, "secret_files": map[string]any{"token": token}, "dry_run": true}, "hook2"},
		{"notification_target_update", map[string]any{"name": "ops-hook", "settings": map[string]any{"method": "put"}, "dry_run": true}, "method"},
		{"notification_matcher_create", map[string]any{"name": "quiet", "targets": []any{"ops-hook"}, "invert": true, "dry_run": true}, "would send what quiet does not match to ops-hook"},
	} {
		got := s.Call(t, c.tool, c.args)
		if said := strings.Join(acctest.Strs(t, got["changes"], "changes"), " "); !strings.Contains(said, c.said) || strings.Contains(fmt.Sprint(got), "t0ken") {
			t.Errorf("%s's dry run = %v, want %q in what it says", c.tool, got, c.said)
		}
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}

	if got := s.Call(t, "notification_target_delete", map[string]any{"name": "ops-hook", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("notification_target_delete = %v", got)
	}
}

package cli

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/clog"
	"github.com/katbyte/go-kt/mcp/server"
	"github.com/katbyte/pve-mcp/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sirupsen/logrus"
)

const (
	testBearer = "s3cret"
	testListen = ":8080"
	coreTool   = "server_info"
)

// Serving itself is go-kt's, tested there. What is this tool's own is what it hands over: the flags, and the names an operator and a client are told.
func TestServeHandsOverTheFlagsAndThisToolsOwnNames(t *testing.T) {
	t.Parallel()

	f, err := load(t, t.TempDir(), nil, "--listen", testListen, "--auth-token", testBearer, "--allow-no-auth")
	if got, want := f.Serve, (server.Options{Listen: testListen, AuthToken: testBearer, AllowNoAuth: true, Name: "pve-mcp", EnvPrefix: "PVE"}); err != nil || got != want {
		t.Errorf("serving with %+v, %v, want %+v", got, err, want)
	}
}

// The health probe has to stay outside the auth check, or a container with a token configured never becomes healthy; the MCP endpoint is behind it,
// and a client sent away is told whose token it lacks.
func TestTheHealthProbeIsOpenAndTheEndpointIsBehindTheToken(t *testing.T) {
	t.Parallel()

	srv := mcp.NewServer(&mcp.Implementation{Name: "pve-mcp", Version: "test"}, nil)
	routes := server.Handler(srv, server.Options{AuthToken: testBearer, Name: toolName, EnvPrefix: envPrefix})

	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, server.HealthPath, http.NoBody))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "ok" {
		t.Errorf("%s with a token configured = %d %q, want 200 ok", server.HealthPath, rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, server.Path, strings.NewReader("{}")))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("%s without a token = %d, want 401", server.Path, rec.Code)
	}
	if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") || !strings.Contains(got, "pve-mcp") {
		t.Errorf("WWW-Authenticate = %q, want a Bearer challenge naming pve-mcp", got)
	}
}

// --listen with no bearer token is an open port, so serve refuses it unless the operator said so in as many words, and the refusal names this tool's
// own variables. It is refused before the PVE is asked anything.
//
//nolint:paralleltest // the environment and the home folder are the process's, and run sets both
func TestServeRefusesAnOpenPortAndAContradiction(t *testing.T) {
	if _, err := run(t, "serve", "--server", testServer, "--token", testToken, "--listen", "127.0.0.1:0"); err == nil || !strings.Contains(err.Error(), "PVE_AUTH_TOKEN") || !strings.Contains(err.Error(), "PVE_ALLOW_NO_AUTH") {
		t.Errorf("--listen with no token = %v, want a refusal naming both ways out", err)
	}
	if _, err := run(t, "serve", "--server", testServer, "--token", testToken, "--enable-delete"); err == nil || !strings.Contains(err.Error(), "--enable-delete needs --enable-write") {
		t.Errorf("--enable-delete alone = %v", err)
	}
	if _, err := run(t, "serve"); err == nil || !strings.Contains(err.Error(), "server") {
		t.Errorf("serve with no PVE = %v", err)
	}
}

// serve says the version it starts as before anything else, as an info line however little the log is set to show, so that a start that is then
// refused still says what refused it.
//
//nolint:paralleltest // the log, the environment and the home folder are the process's own, and run sets them
func TestServeSaysItsVersionFirstWhateverTheLogShows(t *testing.T) {
	var logged bytes.Buffer
	was, level := clog.Log.Out, clog.Log.GetLevel()
	clog.Log.SetOutput(&logged)
	clog.Log.SetLevel(logrus.ErrorLevel)
	t.Cleanup(func() {
		clog.Log.SetOutput(was)
		clog.Log.SetLevel(level)
	})

	if _, err := run(t, "serve"); err == nil {
		t.Fatal("serve started with no PVE to serve")
	}
	if want := `level=info msg="pve-mcp ` + versionLine() + ` starting"`; !strings.Contains(logged.String(), want) {
		t.Errorf("serve logged %q, want a line with %s", logged.String(), want)
	}
}

// `pve-mcp tools` needs no PVE, so it has to work with nothing configured.
//
//nolint:paralleltest // the environment and the home folder are the process's, and run sets both
func TestToolsListsWhatWouldBeRegisteredWithNothingConfigured(t *testing.T) {
	out, err := run(t, "tools")
	if err != nil {
		t.Fatalf("tools: %v", err)
	}

	// the default is core and the audits, so their tools are listed, every one a read, and counted
	core, audits := tools.Toolsets["core"], tools.Toolsets["audit"]
	listed := len(core) + len(audits)
	for _, want := range slices.Concat([]string{fmt.Sprintf("core (%d)", len(core)), fmt.Sprintf("audit (%d)", len(audits)), fmt.Sprintf("%d tools: %d read, 0 write, 0 delete", listed, listed)}, core, audits) {
		if !strings.Contains(out, want) {
			t.Errorf("%q missing from `tools`:\n%s", want, out)
		}
	}
	// and it says how to get more
	for _, want := range []string{"toolsets: all, access, audit, backups, cluster, core, disks, firewall, guests, ha, hardware, monitor, nodes, provision, replication, sdn, storage, tasks", "families: acl, audit, backup, cluster, cpu, firewall, group, guest, ha, mapping, metric, node, notification, pool, realm, replication, role, schedule, sdn, server, storage, task, template, tfa, token, user", "--toolsets all", "PVE_TOOLSETS"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q missing from the footer:\n%s", want, out)
		}
	}
	// one line a tool: its name, its kind and its first sentence
	for line := range strings.SplitSeq(out, "\n") {
		if strings.Contains(line, coreTool) && (!strings.Contains(line, " read ") || strings.Count(line, ". ") > 0) {
			t.Errorf("the line for %s is not its name, kind and one sentence: %q", coreTool, line)
		}
	}
}

// What the listing holds follows the flags, and a choice that cannot be made is refused as serve refuses it.
//
//nolint:paralleltest // the environment and the home folder are the process's, and run sets both
func TestToolsFollowsTheFlags(t *testing.T) {
	if out, err := run(t, "tools", "--allow-tools", "server_*", "-q"); err != nil || strings.TrimSpace(out) != coreTool {
		t.Errorf("tools --allow-tools server_* -q = %q, %v", out, err)
	}
	if out, err := run(t, "tools", "--toolsets", "all", "--deny-tools", "*_list,audit_*,*_info", "-q"); err != nil || !slices.Equal(strings.Fields(out), []string{"backup_config", "backup_job_get", "cluster_get", "cluster_log", "cluster_options_get", "firewall_get", "firewall_log", "guest_agent", "guest_backups", "guest_cloudinit_get", "guest_get", "guest_history", "ha_status", "node_access_log", "node_capabilities", "node_get", "node_hardware", "node_history", "node_journal", "node_settings_get", "node_update_history", "node_updates", "pool_get", "schedule_check", "sdn_status", "storage_content", "storage_history", "storage_scan", "task_get", "task_log", "user_permissions"}) {
		t.Errorf("tools --toolsets all --deny-tools *_list,audit_*,*_info -q = %q, %v", out, err)
	}

	out, err := run(t, "tools", "--toolsets", "all", "--enable-write", "-q")
	if err != nil || !strings.Contains(out, "guest_start") || strings.Contains(out, "guest_snapshot_delete") {
		t.Errorf("with --enable-write the deletes are listed, or the writes are not: %v\n%s", err, out)
	}
	if out, err = run(t, "tools", "--toolsets", "all", "--enable-write", "--enable-delete", "-q"); err != nil || !strings.Contains(out, "guest_snapshot_delete") {
		t.Errorf("with everything enabled a delete is missing: %v\n%s", err, out)
	}

	if _, err = run(t, "tools", "--enable-delete"); err == nil || !strings.Contains(err.Error(), "--enable-delete needs --enable-write") {
		t.Errorf("tools --enable-delete alone = %v", err)
	}
	for _, flags := range []string{"--ask", "--ask --enable-delete"} {
		if _, err = run(t, append([]string{"tools"}, strings.Fields(flags)...)...); err == nil || !strings.Contains(err.Error(), "--enable-write") {
			t.Errorf("tools %v = %v, want a refusal naming --enable-write", flags, err)
		}
	}
	if got, err := run(t, "tools", "--toolsets", "all", "--enable-write", "--ask"); err != nil || !strings.Contains(got, "write, asks") || strings.Contains(got, "delete, asks") || !strings.Contains(got, "--enable-delete registers them, each asking first too") {
		t.Errorf("tools --enable-write --ask = %v\n%s", err, got)
	}
	if _, err = run(t, "tools", "--toolsets", "nope"); err == nil || !strings.Contains(err.Error(), "core") || !strings.Contains(err.Error(), "guest") {
		t.Errorf("an unknown toolset = %v, want an error naming the sets and families", err)
	}
}

// A build from a checkout is stamped with how far past the tag it is and the commit, so the commit is not said twice; a release is stamped its tag
// alone, so its commit is added; a build stamped with no commit says the version as it is.
func TestTheVersionNamesItsCommitOnce(t *testing.T) {
	t.Parallel()

	const commit = "bfa4166"
	for _, c := range []struct{ version, commit, want string }{
		{"v0.1.0+6@gbfa4166", commit, "v0.1.0+6@gbfa4166"},
		{"v0.1.0+6@gbfa4166-dirty", commit, "v0.1.0+6@gbfa4166-dirty"},
		{"v0.1.0", commit, "v0.1.0 (commit bfa4166)"},
		{"ci", "unknown", "ci"},
		{"dev", "", "dev"},
	} {
		if got := versionOf(c.version, c.commit); got != c.want {
			t.Errorf("versionOf(%q, %q) = %q, want %q", c.version, c.commit, got, c.want)
		}
	}
}

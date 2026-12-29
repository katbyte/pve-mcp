//go:build acceptance

// The binary, not the package. The rest of this suite drives tools.RegisterAll in process, which is every line of tool code the binary runs; what it
// never touches is the layer around it: stdio, the flags and environment reaching the server, the HTTP routes, and what a bad start says. Those break
// silently: a stray line on stdout corrupts the protocol and a client simply fails to connect, with every other test green.
//
// So this is a smoke test: the real binary, built from this checkout, spoken to as a client speaks to it, against the same PVE. It runs before the
// cluster is made, against the first node on its own.
package tools_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/go-kt/mcp/server"
	"github.com/katbyte/pve-mcp/cli"
	"github.com/katbyte/pve-mcp/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// binary is pve-mcp built from this checkout, once for the run. What it must never write is set once the suite knows its tokens.
var binary = &acctest.Binary{Root: "../..", Name: "pve-mcp", CoverPkg: "./tools/...,./cli/...,./sdk/..."}

// serverEnv is the environment a client would give the binary: the first node, its certificate's fingerprint, and root's token.
func serverEnv(t *testing.T, extra ...string) []string {
	t.Helper()

	return acctest.BareEnv(t, append([]string{"PVE_SERVER=" + test.server, "PVE_FINGERPRINT=" + test.fingerprint, "PVE_TOKEN=" + test.token}, extra...)...)
}

// secrets are what the binary must never write: root's password, and both tokens whole and their secrets alone.
func secrets() []string {
	tokens := []string{test.token, test.made.AuditorToken}
	out := make([]string, 0, 1+2*len(tokens))
	out = append(out, test.password)
	for _, token := range tokens {
		_, secret, _ := strings.Cut(token, "=")
		out = append(out, token, secret)
	}

	return out
}

// run runs the binary to its end, started in an empty folder, and answers what it wrote and whether it failed.
func run(t *testing.T, env []string, args ...string) (stdout, stderr string, err error) {
	t.Helper()

	if !suite.Ready {
		t.Skip(suite.NotReady)
	}

	return binary.Run(t, "", env, args...)
}

// stdio starts "pve-mcp serve" as a client does, in an empty folder, connects an MCP session over its stdin and stdout, and keeps everything it
// wrote to each stream so a test can read them.
func stdio(t *testing.T, env []string, args ...string) (session *mcp.ClientSession, wrote, wroteErr *acctest.Output) {
	t.Helper()

	if !suite.Ready {
		t.Skip(suite.NotReady)
	}

	return binary.Stdio(t, "", env, append([]string{"serve"}, args...)...)
}

// registers is what tools.RegisterAll registers in process for the options, sorted: what the binary has to list for the flags that make them.
func registers(t *testing.T, opts tools.Options) []string {
	t.Helper()

	srv := mcp.NewServer(&mcp.Implementation{Name: "binary-test", Version: "0"}, &mcp.ServerOptions{Capabilities: server.FixedTools()})
	names, err := tools.RegisterAll(srv, root, opts)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)

	return names
}

// said is the text of a tool's answer.
func said(res *mcp.CallToolResult) string {
	var text strings.Builder
	for _, content := range res.Content {
		if piece, isText := content.(*mcp.TextContent); isText {
			text.WriteString(piece.Text)
		}
	}

	return text.String()
}

// reachedThrough says whether server_info through a session answers for the test PVE with root's token, which proves the address, the certificate
// and the token all reached the connection the binary made.
func reachedThrough(t *testing.T, session *mcp.ClientSession) bool {
	t.Helper()

	v, err := root.GetVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	info, err := acctest.Over(t.Context(), session).Invoke("server_info", nil)
	if err != nil {
		t.Fatalf("server_info through the binary: %v", err)
	}

	return info["version"] == v.Answer.Version && slices.Contains(acctest.Strs(t, info["privileges"], "privileges"), "VM.PowerMgmt")
}

// MCP over stdio uses stdout for the protocol: one line of anything else - a print, a log line, a cobra message - corrupts the stream, and the client
// fails to connect with every test still green. So the binary is run at the most verbose log level and every line it writes to stdout is checked.
//
//nolint:paralleltest // the tests share one PVE, asked one thing at a time
func TestTheBinarySpeaksOnlyTheProtocolOnStdout(t *testing.T) {
	session, out, errOut := stdio(t, serverEnv(t, "PVE_LOG=TRACE"), "--toolsets", "all")

	if !reachedThrough(t, session) {
		t.Error("server_info through the binary does not answer for the test PVE with root's token")
	}
	if err := session.Close(); err != nil {
		t.Errorf("closing the session: %v", err)
	}

	for i, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var msg struct {
			JSONRPC string `json:"jsonrpc"`
		}
		if err := json.Unmarshal([]byte(line), &msg); err != nil || msg.JSONRPC != "2.0" {
			t.Fatalf("stdout line %d is not a protocol message, which breaks the stream: %q", i+1, line)
		}
	}

	// what must not be on stdout does happen, on stderr: the version it started as first, the start, and the traffic at trace
	logged := errOut.String()
	if first, _, _ := strings.Cut(logged, "\n"); !strings.Contains(first, "pve-mcp ") || !strings.Contains(first, " starting") {
		t.Errorf("stderr does not open with the version the binary started as: %q", first)
	}
	if !strings.Contains(logged, "registered") || !strings.Contains(logged, "/api2/json/version") {
		t.Errorf("stderr has no start line and no traffic at trace level: %q", logged)
	}
}

// The flags and the environment have to reach the running server, not just parse: what a client lists is what the same options register in process.
//
//nolint:paralleltest // the tests share one PVE, asked one thing at a time
func TestTheBinaryRegistersWhatTheFlagsAsk(t *testing.T) {
	for _, c := range []struct {
		name string
		env  []string
		args []string
		want tools.Options
	}{
		{name: "the default sets", want: tools.Options{Toolsets: cli.DefaultToolsets}},
		{name: "a toolset from the environment, with core beside it", env: []string{"PVE_TOOLSETS=backups"}, want: tools.Options{Toolsets: []string{"backups"}}},
		{name: "--allow-tools alone is only the tools it names", args: []string{"--allow-tools", "server_*"}, want: tools.Options{Allow: []string{"server_*"}}},
		{name: "--deny-tools takes away", args: []string{"--toolsets", "all", "--deny-tools", "server_*,*_get,*_list"}, want: tools.Options{Toolsets: []string{registry.All}, Deny: []string{"server_*", "*_get", "*_list"}}},
		{name: "--deny-tools from the environment", env: []string{"PVE_DENY_TOOLS=*_info,*_get"}, want: tools.Options{Toolsets: cli.DefaultToolsets, Deny: []string{"*_info", "*_get"}}},
		{name: "--enable-write and --enable-delete add the tools that change and delete", args: []string{"--toolsets", "all", "--enable-write", "--enable-delete"}, want: tools.Options{Toolsets: []string{registry.All}, EnableWrite: true, EnableDelete: true}},
	} {
		t.Run(c.name, func(t *testing.T) { //nolint:paralleltest // as the test
			session, _, _ := stdio(t, serverEnv(t, c.env...), c.args...)
			if listed, want := acctest.ToolNamesOf(t, session), registers(t, c.want); !slices.Equal(listed, want) {
				t.Errorf("registered %v, want %v", listed, want)
			}
		})
	}
}

// The settings file is the one in the home folder, or the one --config names, so a token need not be in .mcp.json. One in the folder the binary is
// started in is not read.
//
//nolint:paralleltest // the tests share one PVE, asked one thing at a time
func TestTheBinaryReadsItsSettingsFile(t *testing.T) {
	named := filepath.Join(t.TempDir(), "settings")
	if err := os.WriteFile(named, []byte("SERVER="+test.server+"\nTOKEN="+test.token+"\nFINGERPRINT="+test.fingerprint+"\nPVE_TOOLSETS=backups\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// nothing in the environment: the file is all it has
	session, _, _ := stdio(t, acctest.BareEnv(t), "--config", named)
	if listed, want := acctest.ToolNamesOf(t, session), registers(t, tools.Options{Toolsets: []string{"backups"}}); !slices.Equal(listed, want) {
		t.Errorf("the toolset in the settings file was not used: registered %v, want %v", listed, want)
	}
	if !reachedThrough(t, session) {
		t.Error("the address, the fingerprint and the token in the settings file did not reach the connection")
	}

	// the same file as the home folder's
	home := t.TempDir()
	if err := os.Rename(named, filepath.Join(home, ".pve-mcp")); err != nil {
		t.Fatal(err)
	}
	if out, _, err := run(t, acctest.BareEnv(t, "HOME="+home), "info"); err != nil || !strings.HasPrefix(out, "Proxmox VE ") {
		t.Errorf("info with only the home folder's settings file wrote %q and ended %v", out, err)
	}

	// and as one in the folder started in, which is left alone
	if _, stderr, err := binary.Run(t, home, acctest.BareEnv(t), "info"); err == nil || !strings.Contains(stderr, "server parameter can't be empty") {
		t.Errorf("info started beside a settings file, with none in home, ended %v having written %q; want it to have no PVE", err, stderr)
	}
}

// --listen has to serve the protocol at /mcp behind the bearer check, answer the health probe a container watches, stay up, and stop when asked.
//
//nolint:paralleltest // the tests share one PVE, asked one thing at a time
func TestTheBinaryServesHTTP(t *testing.T) {
	const token = "zzyzx-binary-token" //nolint:gosec // G101: a made-up value for the throwaway server, which is no credential of anything real

	if !suite.Ready {
		t.Skip(suite.NotReady)
	}
	base, wrote, stop := binary.HTTP(t, "", serverEnv(t), "serve", "--auth-token", token, "--toolsets", "all")
	ctx := context.WithoutCancel(t.Context())

	// get answers the status and the challenge, if any
	get := func(path, auth string) (status int, challenge string) {
		t.Helper()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if err := res.Body.Close(); err != nil {
			t.Fatal(err)
		}

		return res.StatusCode, res.Header.Get("WWW-Authenticate")
	}

	t.Run("the endpoint is behind the bearer check", func(t *testing.T) { //nolint:paralleltest // each step needs the one before it
		if status, challenge := get(server.Path, ""); status != http.StatusUnauthorized {
			t.Errorf("GET %s with no token = %d, want 401", server.Path, status)
		} else if !strings.Contains(challenge, "Bearer") {
			t.Errorf("no Bearer challenge: %q", challenge)
		}
		if status, _ := get(server.Path, "Bearer nope"); status != http.StatusUnauthorized {
			t.Errorf("GET %s with the wrong token = %d, want 401", server.Path, status)
		}
		// the PVE's own token is not the one this endpoint takes
		if status, _ := get(server.Path, "Bearer "+test.token); status != http.StatusUnauthorized {
			t.Errorf("GET %s with the PVE's token = %d, want 401", server.Path, status)
		}
		if status, _ := get("/nope", "Bearer "+token); status != http.StatusNotFound {
			t.Errorf("GET /nope = %d, want 404", status)
		}
	})

	// the session stays open through the stop below, as a client still connected when the container is stopped would
	var session *mcp.ClientSession
	t.Run("and serves the protocol with it", func(t *testing.T) { //nolint:paralleltest // each step needs the one before it
		var err error
		session, err = mcp.NewClient(&mcp.Implementation{Name: "binary-test", Version: "0"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: base + server.Path, HTTPClient: &http.Client{Transport: acctest.Bearer(token)}}, nil)
		if err != nil {
			t.Fatalf("connecting over HTTP: %v\n%s", err, wrote)
		}
		t.Cleanup(func() { _ = session.Close() })

		if !reachedThrough(t, session) { //nolint:contextcheck // the helper asks with the test's own context
			t.Error("server_info over HTTP does not answer for the test PVE with root's token")
		}
	})

	// a container gets ten seconds to stop before it is killed
	t.Run("and stops when asked, with a client still connected", func(t *testing.T) { //nolint:paralleltest // each step needs the one before it
		if session == nil {
			t.Skip("no session to hold open")
		}
		if err := stop(5 * time.Second); err != nil {
			t.Errorf("stopping with a client connected: %v\n%s", err, wrote)
		}
	})
}

// A start that cannot work has to say so and stop. A client waiting on stdio sees nothing at all otherwise, and a container restarts in a loop.
//
//nolint:paralleltest // the tests share one PVE, asked one thing at a time
func TestTheBinaryRefusesAStartItCannotMake(t *testing.T) {
	for _, c := range []struct {
		name string
		env  []string
		args []string
		says string
	}{
		{name: "no PVE", env: acctest.BareEnv(t), says: "server parameter can't be empty"},
		{name: "no token", env: acctest.BareEnv(t, "PVE_SERVER="+test.server), says: "token parameter can't be empty"},
		{name: "an address over plain http, which would send the token in the open", env: acctest.BareEnv(t, "PVE_SERVER=http://"+strings.TrimPrefix(test.server, "https://"), "PVE_TOKEN="+test.token), says: "PVE answers on https"},
		{name: "a token written as Proxmox Backup Server writes one", env: acctest.BareEnv(t, "PVE_SERVER="+test.server, "PVE_TOKEN=root@pam!zzyzx:00000000-0000-4000-8000-000000000000"), says: "Proxmox Backup Server"},
		{name: "--listen with no auth token", args: []string{"--listen", "127.0.0.1:0"}, says: "--auth-token"},
		{name: "a toolset that does not exist", args: []string{"--toolsets", "zzyzx"}, says: "zzyzx"},
		{name: "an allow pattern matching nothing", args: []string{"--allow-tools", "zzyzx_*"}, says: "zzyzx_*"},
		{name: "deleting with no leave to change", args: []string{"--enable-delete"}, says: "--enable-delete needs --enable-write"},
		{name: "asking with nothing to ask about", args: []string{"--ask"}, says: "--ask needs --enable-write"},
		{name: "a flag there is none of", args: []string{"--zzyzx"}, says: "zzyzx"},
	} {
		t.Run(c.name, func(t *testing.T) { //nolint:paralleltest // as the test
			env := c.env
			if env == nil {
				env = serverEnv(t)
			}
			if stdout, stderr, err := run(t, env, append([]string{"serve"}, c.args...)...); err == nil || !strings.Contains(stdout+stderr, c.says) {
				t.Errorf("ended %v having said %q, want a refusal naming %q", err, stdout+stderr, c.says)
			}
		})
	}
}

// The PVE is asked nothing at start, so a token it will not take is not a start the binary refuses: it is what the first tool says, in words a
// person can act on and with no token in them. The token is made up, its secret one PVE never made.
//
//nolint:paralleltest // the tests share one PVE, asked one thing at a time
func TestTheBinarySaysTheTokenIsWrongWhenAToolIsCalled(t *testing.T) {
	const wrong = "root@pam!zzyzx=00000000-0000-4000-8000-000000000000"

	session, out, errOut := stdio(t, acctest.BareEnv(t, "PVE_SERVER="+test.server, "PVE_FINGERPRINT="+test.fingerprint, "PVE_TOKEN="+wrong))
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "server_info"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("server_info with a wrong token answered %v", res.StructuredContent)
	}
	if text := said(res); !strings.Contains(text, "the API token was refused") {
		t.Errorf("with a wrong token the binary says %q", text)
	}
	if strings.Contains(said(res)+out.String()+errOut.String(), "00000000-0000-4000-8000-000000000000") {
		t.Error("the token that was refused is repeated in what the binary wrote")
	}
}

// The commands a person runs to check an install, rather than a client.
//
//nolint:paralleltest // the tests share one PVE, asked one thing at a time
func TestTheBinarysCommandsForAPerson(t *testing.T) {
	output := func(t *testing.T, args ...string) string {
		t.Helper()

		out, _, err := run(t, serverEnv(t), args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}

		return out
	}

	if got := output(t, "version"); !strings.HasPrefix(got, "pve-mcp ") {
		t.Errorf("version = %q", got)
	}
	// tools needs no PVE, and says what it would register
	every := registers(t, tools.Options{Toolsets: []string{registry.All}, EnableWrite: true, EnableDelete: true})
	if got := strings.Fields(output(t, "tools", "-q", "--toolsets", "all", "--enable-write", "--enable-delete")); !slices.Equal(slices.Sorted(slices.Values(got)), every) {
		t.Errorf("tools -q listed %v, and the server registers %v", got, every)
	}

	v, err := root.GetVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := output(t, "info"); !strings.HasPrefix(got, "Proxmox VE "+v.Answer.Version+" at ") {
		t.Errorf("info = %q", got)
	}
}

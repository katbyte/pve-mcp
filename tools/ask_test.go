package tools

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/go-kt/mcp/server"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// asker is a client session to a server with Ask, whose person answers every question with say, and the questions they were put.
func asker(t *testing.T, p *pvetest.Server, say string) (suite *acctest.Suite, asked func() []string) {
	t.Helper()

	srv := mcp.NewServer(&mcp.Implementation{Name: "pve", Title: "Proxmox VE", Version: "0"}, &mcp.ServerOptions{Capabilities: server.FixedTools()})
	if _, err := RegisterAll(srv, p.Client(), Options{Toolsets: []string{mcpregistry.All}, EnableWrite: true, EnableDelete: true, Ask: true}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st, ct := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var questions []string
	answer := func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		mu.Lock()
		defer mu.Unlock()
		questions = append(questions, req.Params.Message)

		return &mcp.ElicitResult{Action: say}, nil
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, &mcp.ClientOptions{ElicitationHandler: answer}).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	return acctest.Over(ctx, cs), func() []string {
		mu.Lock()
		defer mu.Unlock()

		return append([]string(nil), questions...)
	}
}

// With --ask, a tool that changes something runs only once the person at the client says yes to that call, and is not run when they say no. A
// call that only says what it would do, a dry run or a removal without confirm, is not asked about, nor is a tool that only reads, nor a call with
// a misspelt argument, which is refused first. A client that cannot ask its user is refused.
func TestAChangeWaitsForThePersonToSayYes(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/lxc/101/status/current", `{"status":"stopped","vmid":101}`)
	upid := pvetest.UPID("pve1", "vzstart", "101", "root@pam", ago(time.Second))
	p.Answer("POST /nodes/pve1/lxc/101/status/start", `"`+upid+`"`)
	ended(p, upid, "vzstart", "101")
	p.Answer("DELETE /storage/pbs1", `null`)
	start := map[string]any{"guest": "db", "wait": 5}
	started := func() int { return len(p.Requests("POST /nodes/pve1/lxc/101/status/start")) }

	yes, asked := asker(t, p, "accept")
	yes.Call(t, "guest_start", with(start, "dry_run", true))
	yes.Call(t, "guest_list", nil)
	yes.Call(t, "storage_remove", map[string]any{"storage": "pbs1"})
	if msg := yes.CallErr(t, "guest_start", with(start, "dryrun", true)); !strings.Contains(msg, "dryrun") {
		t.Errorf("a misspelt dry_run = %q, want it refused by name", msg)
	}
	if q := asked(); len(q) != 0 {
		t.Errorf("a call that changes nothing was asked about: %q", q)
	}
	yes.Call(t, "guest_start", start)
	yes.Call(t, "storage_remove", map[string]any{"storage": "pbs1", "confirm": true})
	q := asked()
	if len(q) != 2 || started() != 1 || len(p.Requests("DELETE /storage/pbs1")) != 1 {
		t.Fatalf("after a yes, asked %q, started %d", q, started())
	}
	if want := "Proxmox VE: run guest_start? It stops and removes nothing.\nguest: db\nwait: 5\nStart a guest that is stopped."; q[0] != want {
		t.Errorf("starting a guest asked %q, want %q", q[0], want)
	}
	if want := "Proxmox VE: run storage_remove? Its backups stay, and it can be added again.\nstorage: pbs1\nTake a storage out of PVE's setup."; q[1] != want {
		t.Errorf("removing a storage asked %q, want %q", q[1], want)
	}

	no, _ := asker(t, p, "decline")
	if msg := no.CallErr(t, "guest_start", start); !strings.Contains(msg, "did not say yes, so guest_start was not run") || started() != 1 {
		t.Errorf("after a no = %q, started %d", msg, started())
	}
	if msg := session(t, p, Options{EnableWrite: true, Ask: true}).CallErr(t, "guest_start", start); !strings.Contains(msg, "this client cannot ask its user") || started() != 1 {
		t.Errorf("a client that cannot ask = %q, started %d", msg, started())
	}
}

// with is a tool's arguments with one set to value, in place of what it was.
func with(args map[string]any, name string, value any) map[string]any {
	out := maps.Clone(args)
	out[name] = value

	return out
}

// --ask loads nothing: it has the write and delete tools --enable-write and --enable-delete load ask first. Without --enable-write there is nothing
// to ask about, and it is refused, saying what to add.
func TestAskOnlyAsksAboutWhatIsLoaded(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		opts  Options
		kinds []string // the kinds of tool that load
		asks  bool
	}{
		{Options{EnableWrite: true}, []string{"read", "write"}, false},
		{Options{EnableWrite: true, Ask: true}, []string{"read", "write"}, true},
		{Options{EnableWrite: true, EnableDelete: true, Ask: true}, []string{"read", "write", "delete"}, true},
	} {
		c.opts.Toolsets = []string{mcpregistry.All}
		list, err := Describe(c.opts)
		if err != nil {
			t.Fatalf("with %+v: %v", c.opts, err)
		}
		kinds := map[string]bool{}
		for _, tool := range list {
			kinds[tool.Kind] = true
			if tool.Asks != (c.asks && tool.Kind != "read") {
				t.Errorf("with %+v, %s, a %s tool, asks %v", c.opts, tool.Name, tool.Kind, tool.Asks)
			}
		}
		if got := slices.Sorted(maps.Keys(kinds)); !slices.Equal(got, slices.Sorted(slices.Values(c.kinds))) {
			t.Errorf("with %+v, %v tools load, want %v", c.opts, got, c.kinds)
		}
	}

	for _, opts := range []Options{{Ask: true}, {Ask: true, EnableDelete: true}} {
		opts.Toolsets = []string{mcpregistry.All}
		if _, err := Describe(opts); err == nil || !strings.Contains(err.Error(), "--enable-write") {
			t.Errorf("with %+v: %v, want a refusal naming --enable-write", opts, err)
		}
		if _, err := RegisterAll(mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, &mcp.ServerOptions{Capabilities: server.FixedTools()}), unreachable(t), opts); err == nil {
			t.Errorf("registering with %+v was not refused", opts)
		}
	}
	if _, err := Describe(Options{Toolsets: []string{mcpregistry.All}, Ask: true}); err == nil || !strings.Contains(err.Error(), "--ask needs --enable-write (PVE_ENABLE_WRITE=true)") {
		t.Errorf("--ask alone = %v", err)
	}
}

// The question about moving a guest says what that move costs: a running container is down while it moves, a machine moved online goes on running.
func TestAMoveSaysWhatItCosts(t *testing.T) {
	t.Parallel()

	for args, want := range map[string]string{
		`{"guest":"db","node":"pve2","restart":true}`: "The container is down while it moves.",
		`{"guest":"web","node":"pve2","online":true}`: "It keeps running while it moves.",
		`{"guest":"db","node":"pve2"}`:                migrateRisk,
	} {
		got, err := migrateAsked(t.Context(), mcpregistry.AskedCall{Arguments: []byte(args), Risk: migrateRisk})
		if err != nil || !strings.Contains(got.Risk, want) {
			t.Errorf("moving with %s: risk %q, %v; want %q", args, got.Risk, err, want)
		}
	}
	// go-kt checks the arguments first, so this is never handed what does not read; if it were, the call is refused rather than asked about
	if _, err := migrateAsked(t.Context(), mcpregistry.AskedCall{Arguments: []byte(`not an object`)}); err == nil {
		t.Error("arguments that do not read were let through")
	}
}

// Adding a backup server shows the person the token's id and the secret file's path, which are only named like credentials. A secret put in either
// by mistake is refused before anyone is asked, in words that do not repeat it.
func TestAddingABackupServerShowsWhichTokenAndFile(t *testing.T) {
	t.Parallel()

	p := bothOnline(t)
	s, asked := asker(t, p, "decline")
	file := secretFile(t, 0o600)
	s.Secret(pbsSecret)

	s.CallErr(t, "storage_add_pbs", pbsArgs(t, map[string]any{"secret_file": file}))
	q := asked()
	if len(q) != 1 || !strings.Contains(q[0], "token: pve@pbs!backup\n") || !strings.Contains(q[0], "secret_file: "+file+"\n") {
		t.Fatalf("adding a backup server asked %q", q)
	}

	for name, value := range map[string]string{"token": "pve@pbs!backup:" + pbsSecret, "secret_file": pbsSecret} {
		if msg := s.CallErr(t, "storage_add_pbs", pbsArgs(t, map[string]any{name: value})); !strings.Contains(msg, name) || !strings.Contains(msg, "secret") {
			t.Errorf("a secret in %s = %q, want it refused naming %s", name, msg, name)
		}
	}
	if report := s.LeakReport(); report != "" {
		t.Error(report)
	}
	if q := asked(); len(q) != 1 || len(p.Requests("POST /storage")) != 0 {
		t.Errorf("a secret put in the wrong place was asked about: %q", q)
	}
}

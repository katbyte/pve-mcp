package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/go-kt/mcp/server"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The tools end to end against the canned PVE: the calls a handler makes and the answer it makes of them, with no PVE. The live suite under
// acceptance/tools holds the same tools to a real one.

// everything is the options that register every tool: the ones that change something, and the ones that delete.
var everything = Options{EnableWrite: true, EnableDelete: true}

// session connects an in-memory MCP client to a server registering every tool against the canned PVE, with the given options.
func session(t *testing.T, p *pvetest.Server, opts Options) *acctest.Suite {
	t.Helper()

	srv := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, &mcp.ServerOptions{Capabilities: server.FixedTools()})
	opts.Toolsets = []string{mcpregistry.All}
	if _, err := RegisterAll(srv, p.Client(), opts); err != nil {
		t.Fatal(err)
	}
	srv.AddReceivingMiddleware(eachCallFails(t, p))

	return connect(t, srv)
}

// failure is what the canned server says of a call made to fail.
const failure = "a made-up failure"

// eachCallFails has each tool call that succeeds made again once for every call it made of PVE, from where it started, with that call failing as PVE
// fails one it could not do. The tool must then fail saying what PVE said, or carry on without what the call gave. The canned server is then put
// back as the call that succeeded left it, so the test goes on as written.
func eachCallFails(t *testing.T, p *pvetest.Server) mcp.Middleware {
	t.Helper()

	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, isCall := req.(*mcp.CallToolRequest)
			if !isCall {
				return next(ctx, method, req)
			}
			before, filesBefore := p.Save(), filesOf(t, call)
			res, err := next(ctx, method, req)
			if done, ok := res.(*mcp.CallToolResult); err != nil || !ok || done.IsError {
				return res, err
			}
			after, filesAfter := p.Save(), filesOf(t, call)

			for n, made := range p.Calls()[before.Seen():] {
				p.Restore(before)
				filesBefore.putBack(t)
				p.FailNext(n+1, failure)
				again, aerr := next(ctx, method, req)
				got, isResult := again.(*mcp.CallToolResult)
				switch {
				case aerr != nil:
					t.Errorf("%s with %s failing: %v", call.Params.Name, made, aerr)
				case isResult && got.IsError && !strings.Contains(textOf(got), failure):
					t.Errorf("%s with %s failing = %q, which hides what PVE said", call.Params.Name, made, textOf(got))
				}
			}
			p.Restore(after)
			filesAfter.putBack(t)

			return res, err
		}
	}
}

// files are what the files a call names held, by path, nil for one that was not there, to put back between the times it is made: a tool writes a
// secret only to a file that is not there yet.
type files map[string][]byte

// filesOf are the files a tool call names in its arguments ending _file, as they are now.
func filesOf(t *testing.T, call *mcp.CallToolRequest) files {
	t.Helper()

	var args map[string]any
	_ = json.Unmarshal(call.Params.Arguments, &args)
	out := files{}
	for name, value := range args {
		path, ok := value.(string)
		if !ok || !strings.HasSuffix(name, "_file") || path == "" {
			continue
		}

		// a folder or the like is refused by the tool and never written; a test is never stopped here, as this runs inside the server
		if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
			continue
		}
		held, err := os.ReadFile(path) //nolint:gosec // G304: a file the test itself names
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Error(err)

			continue
		}
		out[path] = held
	}

	return out
}

// putBack has each file hold again what it held, or be gone again. Like filesOf, it runs inside the server, so it never stops the test.
func (f files) putBack(t *testing.T) {
	t.Helper()

	for path, held := range f {
		var err error
		if held == nil {
			err = os.Remove(path)
		} else {
			err = os.WriteFile(path, held, 0o600)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Error(err)
		}
	}
}

// textOf is the text a tool answered.
func textOf(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}

	return b.String()
}

// connect is a client session to a server, closed when the test ends.
func connect(t *testing.T, srv *mcp.Server) *acctest.Suite {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	suite, err := acctest.Connect(ctx, srv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = suite.Session.Close() })

	return suite
}

// unreachable is a client of a PVE that is never called, for the tests of which tools are registered: nothing is asked until a call is made.
func unreachable(t *testing.T) *pve.Client {
	t.Helper()

	c, err := pve.Connect("127.0.0.1:1", pvetest.Token)
	if err != nil {
		t.Fatal(err)
	}

	return c
}

// register is the names RegisterAll registers for the options.
func register(t *testing.T, opts Options) []string {
	t.Helper()

	names, err := RegisterAll(mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, &mcp.ServerOptions{Capabilities: server.FixedTools()}), unreachable(t), opts)
	if err != nil {
		t.Fatal(err)
	}

	return names
}

// refused is what RegisterAll refuses the options with.
func refused(t *testing.T, opts Options) string {
	t.Helper()

	_, err := RegisterAll(mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, &mcp.ServerOptions{Capabilities: server.FixedTools()}), unreachable(t), opts)
	if err == nil {
		t.Errorf("%+v was accepted", opts)

		return ""
	}

	return err.Error()
}

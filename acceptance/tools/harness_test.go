//go:build acceptance

package tools_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/httpc"
	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/go-kt/mcp/server"
	"github.com/katbyte/go-kt/pointer"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/acceptance/layout"
	"github.com/katbyte/pve-mcp/acceptance/setup"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/katbyte/pve-mcp/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// test is the throwaway PVE, as the test environment exported it: pve1's address and certificate, root's password and token, pve2's address and
// certificate, and the Proxmox Backup Server beside them: where pbs-mcp is, where this machine and the nodes reach the server, its certificate, and
// the token pbs-mcp signs in with.
var test struct {
	server, fingerprint, password, token string
	second, secondPrint                  string
	pbs                                  struct{ repo, address, server, port, fingerprint, token string }
	made                                 *setup.Made
}

var (
	// suite is the one client session every test calls the tools through, with root's token and every tool registered, and the record of what was
	// called
	suite = &acctest.Suite{NotReady: "the live tests need the throwaway PVE: make testacc-tools"}
	// root is a client of root's own, for making what a test needs apart from the tools
	root *pve.Client
	// reading is a client of the user who may read everything and change nothing
	reading *pve.Client
)

// runSuite checks the PVE is the throwaway one, sets it up, runs the tests and holds the run to having called every tool and shown no secret, returning
// the code to exit with.
func runSuite(m *testing.M) int {
	for name, into := range map[string]*string{
		"PVE_TEST_SERVER": &test.server, "PVE_TEST_FINGERPRINT": &test.fingerprint, "PVE_TEST_PASSWORD": &test.password, "PVE_TEST_TOKEN": &test.token,
		"PVE_TEST_SECOND_SERVER": &test.second, "PVE_TEST_SECOND_FINGERPRINT": &test.secondPrint,
		"PVE_TEST_PBS_REPO": &test.pbs.repo, "PVE_TEST_PBS_ADDRESS": &test.pbs.address, "PVE_TEST_PBS_SERVER": &test.pbs.server, "PVE_TEST_PBS_PORT": &test.pbs.port,
		"PVE_TEST_PBS_FINGERPRINT": &test.pbs.fingerprint, "PVE_TEST_PBS_TOKEN": &test.pbs.token,
	} {
		if *into = os.Getenv(name); pointer.From(into) == "" {
			fmt.Fprintf(os.Stderr, "%s is not set: the live tests run against the throwaway PVE that \"make testacc-tools\" makes, or one already up with eval \"$(make testenv-up)\"\n", name)

			return 1
		}
	}

	if err := start(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "acceptance setup:", err)

		return 1
	}

	code := m.Run()
	binary.Remove()

	// every registered tool must have answered something above, not only refused it. Only a whole run can say that, so a -run or -skip filter skips
	// the check
	if acctest.WholeRun() {
		report, err := suite.CoverageReport()
		if err != nil {
			fmt.Fprintln(os.Stderr, "\n"+err.Error())
			code = 1
		}
		if report != "" {
			fmt.Fprint(os.Stderr, report)
			code = 1
		}
	}
	if report := suite.LeakReport(); report != "" {
		fmt.Fprint(os.Stderr, report)
		code = 1
	}

	return code
}

// connect is a client of the test PVE, trusting its certificate by fingerprint as an operator would.
func connect(token string) (*pve.Client, error) {
	tls, err := httpc.Certificate{Fingerprint: test.fingerprint}.TLS()
	if err != nil {
		return nil, err
	}

	return pve.Connect(test.server, token, client.WithTLS(tls))
}

// start refuses a PVE that was not made to be thrown away, sets it up, and connects the suite to an MCP server registering every tool on it.
func start(ctx context.Context) error {
	setupCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	tls, err := httpc.Certificate{Fingerprint: test.fingerprint}.TLS()
	if err != nil {
		return err
	}
	login, err := pve.Login(setupCtx, test.server, layout.Root, test.password, client.WithTLS(tls))
	if err != nil {
		return err
	}
	p := &setup.PVE{Root: login, Node: layout.Node, Logf: func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }}
	if err := p.Disposable(setupCtx); err != nil {
		return fmt.Errorf("refusing to run the live tests against the PVE at %s: %w", test.server, err)
	}
	if test.made, err = p.Base(setupCtx); err != nil {
		return fmt.Errorf("setting the PVE up: %w", err)
	}

	if root, err = connect(test.token); err != nil {
		return err
	}
	if reading, err = connect(test.made.AuditorToken); err != nil {
		return err
	}

	connected, err := served(ctx, root, tools.Options{Toolsets: []string{registry.All}, EnableWrite: true, EnableDelete: true, Root: &tools.Root{Password: test.password, Server: test.server, Trust: tls}})
	if err != nil {
		return err
	}
	suite = connected
	_, pbsSecret, _ := strings.Cut(test.pbs.token, ":")
	for _, secret := range []string{test.password, test.token, test.made.AuditorToken, test.pbs.token, pbsSecret} {
		suite.Secret(secret)
	}
	binary.Secrets = secrets()

	return seed()
}

// served is a client session to an MCP server registering the tools the options ask for on a client.
func served(ctx context.Context, c *pve.Client, opts tools.Options) (*acctest.Suite, error) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "pve-mcp-acceptance", Version: "test"}, &mcp.ServerOptions{Capabilities: server.FixedTools()})
	if _, err := tools.RegisterAll(srv, c, opts); err != nil {
		return nil, err
	}

	return acctest.Connect(ctx, srv)
}

// asReader is a client session as the user who may only read, with every read tool. Its calls are not counted towards the run's.
func asReader(t *testing.T) *acctest.Suite {
	t.Helper()

	if !suite.Ready {
		t.Skip(suite.NotReady)
	}
	reader, err := served(t.Context(), reading, tools.Options{Toolsets: []string{registry.All}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Session.Close() })

	return reader
}

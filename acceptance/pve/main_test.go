//go:build acceptance

// Package pve_test holds the generated SDK to a real PVE: the throwaway one .scripts/testenv.sh makes. Each test reads what the tools rely on and
// checks the answer reads into its record whole, and that PVE sends nothing the description leaves out where a tool would miss it. A mistake in the
// description found here is fixed by a named workaround in sdk/pandorest/workarounds, and the test that found it stays to say when it is gone.
//
//	make testacc                                                           # a PVE made, set up, tested and removed
//
//	eval "$(make testenv-up)" && go test -tags acceptance ./acceptance/pve/...   # or against one that is up
package pve_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/katbyte/go-kt/httpc"
	"github.com/katbyte/go-kt/pointer"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
)

// live is the client of the throwaway PVE, with root's token, and what it was given to connect: pve1's address and certificate, root's password
// and token, pve2's address and certificate, for adding it to the cluster, and the backup server beside them: where this machine and the nodes
// reach it, its certificate, and the token its test environment made.
var live struct {
	c                                    *pve.Client
	server, fingerprint, password, token string
	second, secondPrint                  string
	pbs                                  struct{ address, server, port, fingerprint, token string }
}

func TestMain(m *testing.M) {
	for name, into := range map[string]*string{
		"PVE_TEST_SERVER": &live.server, "PVE_TEST_FINGERPRINT": &live.fingerprint, "PVE_TEST_PASSWORD": &live.password, "PVE_TEST_TOKEN": &live.token,
		"PVE_TEST_SECOND_SERVER": &live.second, "PVE_TEST_SECOND_FINGERPRINT": &live.secondPrint,
		"PVE_TEST_PBS_ADDRESS": &live.pbs.address, "PVE_TEST_PBS_SERVER": &live.pbs.server, "PVE_TEST_PBS_PORT": &live.pbs.port, "PVE_TEST_PBS_FINGERPRINT": &live.pbs.fingerprint, "PVE_TEST_PBS_TOKEN": &live.pbs.token,
	} {
		if *into = os.Getenv(name); pointer.From(into) == "" {
			fmt.Fprintf(os.Stderr, "%s is not set: the live tests run against the throwaway PVE that \"make testacc\" makes, or one already up with eval \"$(make testenv-up)\"\n", name)
			os.Exit(1)
		}
	}

	tls, err := httpc.Certificate{Fingerprint: live.fingerprint}.TLS()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if live.c, err = pve.Connect(live.server, live.token, client.WithTLS(tls)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	os.Exit(m.Run())
}

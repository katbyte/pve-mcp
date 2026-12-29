// Command testpve is the part of making a throwaway PVE that a shell cannot do. .scripts/testenv.sh runs the two virtual machines and calls this to
// wait for the PVE nodes in them, and to set them up.
//
//	testpve wait      -server https://127.0.0.1:18006 -second https://127.0.0.1:18011
//	testpve provision -server https://127.0.0.1:18006 -second https://127.0.0.1:18011
//
// Both give each node its address on the link between them, so that they can reach each other. wait leaves the rest as the installer left it but for
// an API token on pve1, for the live tests to set up themselves. provision also sets pve1 up (acceptance/setup). pve2 is left on its own either way,
// for the tests to add to a cluster. Both print, as export lines, what is needed to use them. root's password is read from PVE_TEST_PASSWORD.
package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/katbyte/go-kt/httpc"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/acceptance/layout"
	"github.com/katbyte/pve-mcp/acceptance/setup"
	"github.com/katbyte/pve-mcp/sdk/pve"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "testpve:", err)
		os.Exit(1)
	}
}

func logf(format string, args ...any) { fmt.Fprintf(os.Stderr, "==> "+format+"\n", args...) }

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("say what to do: wait or provision")
	}
	password := os.Getenv("PVE_TEST_PASSWORD")
	if len(password) < 8 {
		return errors.New("PVE_TEST_PASSWORD must hold root's password, eight characters or more")
	}

	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	server := flags.String("server", "https://127.0.0.1:18006", "the address of pve1, the node that is set up")
	second := flags.String("second", "https://127.0.0.1:18011", "the address of pve2, the node left on its own")
	within := flags.Duration("within", 10*time.Minute, "how long the PVE has to start answering")
	wait := flags.Duration("timeout", time.Hour, "how long the whole of it may take")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if args[0] != "wait" && args[0] != "provision" {
		return fmt.Errorf("%s is not wait or provision", args[0])
	}

	ctx, cancel := context.WithTimeout(context.Background(), *wait)
	defer cancel()

	fingerprint, root, err := waitFor(ctx, *server, password, *within)
	if err != nil {
		return err
	}
	secondPrint, secondRoot, err := waitFor(ctx, *second, password, *within)
	if err != nil {
		return err
	}

	p := &setup.PVE{Root: root, Node: layout.Node, Logf: logf}
	other := &setup.PVE{Root: secondRoot, Node: layout.Second, Logf: logf}
	for _, n := range []*setup.PVE{p, other} {
		if err := n.Disposable(ctx); err != nil {
			return err
		}
		if err := n.LinkMade(ctx); err != nil {
			return err
		}
	}
	token, err := p.Token(ctx, layout.Root, layout.Token)
	if err != nil {
		return err
	}

	made := &setup.Made{}
	if args[0] == "provision" {
		if made, err = p.All(ctx); err != nil {
			return err
		}
	}

	for _, line := range exports(*server, fingerprint, password, token, made, [2]string{*second, secondPrint}) {
		fmt.Println(line)
	}

	return nil
}

// steady checks a node goes on answering for a while. An emulated node's API can answer once and then drop connections while the last of its
// services start, so it is taken as up only once it has answered several times in a row.
func steady(ctx context.Context, root *pve.Client) error {
	for range 4 {
		if _, err := root.GetNodes(ctx); err != nil {
			return fmt.Errorf("it answered, then stopped: %w", err)
		}

		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(5 * time.Second):
		}
	}

	return nil
}

// waitFor waits for a PVE that has just been started to take root's login and go on answering, and answers its certificate's fingerprint and the
// login.
func waitFor(ctx context.Context, server, password string, within time.Duration) (string, *pve.Client, error) {
	deadline := time.Now().Add(within)
	for try := 0; ; try++ {
		fingerprint, err := fingerprintOf(ctx, server)
		if err == nil {
			trust, terr := httpc.Certificate{Fingerprint: fingerprint}.TLS()
			if terr != nil {
				return "", nil, terr
			}

			var root *pve.Client
			if root, err = pve.Login(ctx, server, layout.Root, password, client.WithTLS(trust)); err == nil {
				if err = steady(ctx, root); err == nil {
					return fingerprint, root, nil
				}
			}
		}

		if time.Now().After(deadline) {
			return "", nil, fmt.Errorf("the PVE at %s did not take root's login within %s: %w", server, within, err)
		}
		if try%6 == 0 {
			logf("waiting for the PVE at %s to come up: %v", server, err)
		}

		select {
		case <-ctx.Done():
			return "", nil, fmt.Errorf("the PVE at %s never came up: %w (last: %w)", server, context.Cause(ctx), err)
		case <-time.After(10 * time.Second):
		}
	}
}

// fingerprintOf is the fingerprint of the certificate a PVE shows, as its dashboard shows it. It is taken on sight, with nothing to check it
// against, which is right for a PVE made a minute ago by the program asking and for no other.
func fingerprintOf(ctx context.Context, server string) (string, error) {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("%s is not the address of a PVE: give it as https://host:port", server)
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), pve.Port)
	}

	dialing, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	dialer := &tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} //nolint:gosec // G402: see above; the certificate is what is being fetched
	raw, err := dialer.DialContext(dialing, "tcp", host)
	if err != nil {
		return "", err
	}
	defer func() { _ = raw.Close() }()

	conn, ok := raw.(*tls.Conn)
	if !ok || len(conn.ConnectionState().PeerCertificates) == 0 {
		return "", fmt.Errorf("the PVE at %s showed no certificate", server)
	}
	sum := sha256.Sum256(conn.ConnectionState().PeerCertificates[0].Raw)

	return httpc.Fingerprint(sum[:]), nil
}

// exports is what is needed to use the test PVE, as lines a shell takes: pve1's address, its fingerprint, root's password and API token, and pve2's
// address and fingerprint always, and for one that was set up, the auditor's token too.
func exports(server, fingerprint, password, token string, made *setup.Made, second [2]string) []string {
	values := [][2]string{
		{"PVE_TEST_SERVER", server},
		{"PVE_TEST_FINGERPRINT", fingerprint},
		{"PVE_TEST_PASSWORD", password},
		{"PVE_TEST_TOKEN", token},
		{"PVE_TEST_SECOND_SERVER", second[0]},
		{"PVE_TEST_SECOND_FINGERPRINT", second[1]},
	}
	if made.AuditorToken != "" {
		values = append(values, [2]string{"PVE_TEST_AUDITOR_TOKEN", made.AuditorToken})
	}

	lines := make([]string, 0, len(values))
	for _, v := range values {
		lines = append(lines, "export "+v[0]+"='"+strings.ReplaceAll(v[1], "'", `'\''`)+"'")
	}

	return lines
}

package pve_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/httpc"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// This file and the others the client's own code is tested in are written by hand, beside the tests pandorest generates.

// A server can be given as a host name alone, with a port, or as a whole address, and comes out as where PVE answers: https, on 8006 unless it says.
func TestAnAddressIsWherePVEAnswers(t *testing.T) {
	t.Parallel()

	for given, want := range map[string]string{
		"pve1.example.net":                         "https://pve1.example.net:8006",
		"pve1.example.net:9006":                    "https://pve1.example.net:9006",
		"https://pve1.example.net:8006/api2/json/": "https://pve1.example.net:8006",
		"https://proxy.example.net/pve":            "https://proxy.example.net:8006/pve",
		"192.0.2.10":                               "https://192.0.2.10:8006",
		"[2001:db8::10]":                           "https://[2001:db8::10]:8006",
	} {
		if got, err := pve.Address(given); err != nil || got != want {
			t.Errorf("Address(%q) = %q, %v, want %q", given, got, err, want)
		}
	}
	if got, err := pve.Address("\tpve1.example.net/\n"); err != nil || got != "https://pve1.example.net:8006" {
		t.Errorf("an address with space and a slash around it = %q, %v", got, err)
	}

	for given, says := range map[string]string{
		"":                          "no server is given",
		"http://pve1.example.net":   "PVE answers on https, not http",
		"ftp://pve1.example.net":    "not ftp",
		"https://:8006":             "names no host",
		"https://pve1.example.net%": "is not an address",
	} {
		if _, err := pve.Address(given); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("Address(%q) = %v, want it refused saying %q", given, err, says)
		}
	}
}

// A token is taken as PVE shows it, with or without the header's PVEAPIToken= before it, and one that cannot be a PVE token is refused saying why,
// without quoting it.
func TestATokenIsTakenAsPVEShowsOne(t *testing.T) {
	t.Parallel()

	const token = "mcp@pve!read=4f6e1d2c-3b4a-5f6e-9e8a-1d2c3b4a5f6e" //nolint:gosec // G101: a made-up token, and no real one
	for _, given := range []string{token, "PVEAPIToken=" + token, "  " + token + "\n"} {
		if got, err := pve.Token(given); err != nil || got != token {
			t.Errorf("Token(%q) = %q, %v", given, got, err)
		}
	}

	for given, says := range map[string]string{
		"":                                "no API token is given",
		"mcp@pve!read:4f6e1d2c-3b4a-5f6e": "the way Proxmox Backup Server writes one",
		"mcp@pve!read=":                   "not written as PVE shows one",
		"mcp@pve=4f6e1d2c-3b4a-5f6e":      "not written as PVE shows one",
		"read=4f6e1d2c-3b4a-5f6e":         "not written as PVE shows one",
	} {
		_, err := pve.Token(given)
		if err == nil || !strings.Contains(err.Error(), says) || given != "" && strings.Contains(err.Error(), given) {
			t.Errorf("Token(%q) = %v, want it refused saying %q, and not quoted", given, err, says)
		}
	}
}

// The client sends its token as PVE takes one, knows the node by its certificate's fingerprint, and reads an answer out of PVE's {"data": ...}.
func TestTheClientAsksWithItsTokenAndReadsTheAnswer(t *testing.T) {
	t.Parallel()

	s := pvetest.New(t)
	s.Answer("GET /version", `{"version":"9.3.1","release":"9.3","repoid":"0a1b2c3d"}`)

	v, err := s.Client().GetVersion(t.Context())
	if err != nil || v.Answer.Version != "9.3.1" || v.Answer.Release != "9.3" {
		t.Errorf("GetVersion = %+v, %v", v.Answer, err)
	}
}

// A node that shows a certificate other than the one its fingerprint names is refused before the token is sent.
func TestANodeWithAnotherCertificateIsRefused(t *testing.T) {
	t.Parallel()

	s := pvetest.New(t)
	other := strings.Repeat("AB:", 31) + "AB"
	tls, err := httpc.Certificate{Fingerprint: other}.TLS()
	if err != nil {
		t.Fatal(err)
	}
	c, err := pve.Connect(s.URL, pvetest.Token, client.WithTLS(tls))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.GetVersion(t.Context()); err == nil || strings.Contains(err.Error(), pvetest.Token) {
		t.Errorf("GetVersion from a node with another certificate = %v, want it refused, and the token not quoted", err)
	}
	if calls := s.Calls(); len(calls) != 0 {
		t.Errorf("the node was asked %v, with a certificate the client does not trust", calls)
	}
}

// A refusal says what PVE said and, for a 401 or a 403, what it means: a token refused, or one that may not do what was asked.
func TestARefusalSaysWhatPVESaidAndWhatItMeans(t *testing.T) {
	t.Parallel()

	s := pvetest.New(t)
	s.Fail("GET /nodes", http.StatusForbidden, "Permission check failed (/, Sys.Audit)")
	s.Refuse("POST /nodes/pve1/qemu/100/snapshot", map[string]string{"snapname": "invalid format - value does not match the regex pattern", "description": "too long"})
	c := s.Client()

	_, err := c.GetNodes(t.Context())
	if err == nil || !strings.Contains(err.Error(), "Permission check failed (/, Sys.Audit)") || !strings.Contains(err.Error(), "privilege separation") {
		t.Errorf("a 403 = %v, want PVE's words and what a token's permissions are", err)
	}

	_, err = c.PostNodesByNodeQemuByVmidSnapshot(t.Context(), "pve1", 100, pve.PostNodesByNodeQemuByVmidSnapshotRequest{Snapname: "a b"})
	if err == nil || !strings.Contains(err.Error(), "description: too long") || !strings.Contains(err.Error(), "snapname: invalid format") {
		t.Errorf("a 400 = %v, want each value's reason, by name", err)
	}

	refused := pvetest.New(t)
	refused.Unauthorized()
	wrong, err := pve.Connect(refused.URL, "mcp@pve!read=00000000-0000-0000-0000-000000000000", tlsOf(t, refused))
	if err != nil {
		t.Fatal(err)
	}
	_, err = wrong.GetVersion(t.Context())
	if !client.IsUnauthorized(err) || !strings.Contains(err.Error(), "the API token was refused") || strings.Contains(err.Error(), "00000000-0000") {
		t.Errorf("a token PVE does not take = %v, want it said, without the token", err)
	}
}

// A login with a password gets a ticket, which every call after sends as PVE's cookie, with the cross-site token beside a change; the password is
// never in an error.
func TestALoginSendsItsTicketAfter(t *testing.T) {
	t.Parallel()

	s := pvetest.New(t)
	s.Answer("POST /access/ticket", `{"username":"root@pam","ticket":"`+pvetest.Ticket+`","CSRFPreventionToken":"`+pvetest.CSRF+`"}`)
	s.Answer("GET /version", `{"version":"9.3.1"}`)
	s.Answer("POST /access/users/root@pam/token/mcp", `{"full-tokenid":"root@pam!mcp","value":"4f6e1d2c-3b4a-5f6e-9e8a-1d2c3b4a5f6e"}`)

	c, err := pve.Login(t.Context(), s.URL, "root@pam", "a-throwaway-password", tlsOf(t, s))
	if err != nil {
		t.Fatal(err)
	}
	if sent := s.Last("POST /access/ticket"); sent.Sent("username") != `"root@pam"` || sent.Sent("password") != `"a-throwaway-password"` {
		t.Errorf("the login sent %s", sent.Body)
	}
	if _, err := c.GetVersion(t.Context()); err != nil {
		t.Error(err)
	}
	if _, err := c.PostAccessUsersByUseridTokenByTokenid(t.Context(), "root@pam", "mcp", pve.PostAccessUsersByUseridTokenByTokenidRequest{}); err != nil {
		t.Error(err)
	}

	refused := pvetest.New(t)
	refused.Unauthorized()
	_, err = pve.Login(t.Context(), refused.URL, "root@pam", "a-throwaway-password", tlsOf(t, refused))
	if err == nil || !strings.Contains(err.Error(), "logging in to") || strings.Contains(err.Error(), "a-throwaway-password") {
		t.Errorf("a refused login = %v, want it said, without the password", err)
	}
}

// A login PVE answers with no ticket is not taken for one.
func TestALoginWithNoTicketFails(t *testing.T) {
	t.Parallel()

	s := pvetest.New(t)
	s.Answer("POST /access/ticket", `{"username":"root@pam"}`)

	_, err := pve.Login(context.Background(), s.URL, "root@pam", "a-throwaway-password", tlsOf(t, s))
	if err == nil || !strings.Contains(err.Error(), "no ticket") {
		t.Errorf("a login with no ticket = %v", err)
	}
	if _, err := pve.Login(t.Context(), "http://pve1.example.net", "root@pam", "x", tlsOf(t, s)); err == nil || errors.Is(err, context.Canceled) {
		t.Errorf("a login over http = %v, want it refused", err)
	}
}

// tlsOf is how a client trusts the canned server: by its certificate's fingerprint.
func tlsOf(t *testing.T, s *pvetest.Server) client.Option {
	t.Helper()

	tls, err := httpc.Certificate{Fingerprint: s.Fingerprint()}.TLS()
	if err != nil {
		t.Fatal(err)
	}

	return client.WithTLS(tls)
}

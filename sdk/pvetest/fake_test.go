package pvetest_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/katbyte/go-kt/httpc"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// recorder is a test the canned server reports to, which keeps what it was told rather than failing: so that a test can see the server object.
type recorder struct {
	testing.TB

	mu   sync.Mutex
	said []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.said = append(r.said, fmt.Sprintf(format, args...))
}

// objected is what the canned server objected to, as one text.
func (r *recorder) objected() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return strings.Join(r.said, "\n")
}

// watched is a canned server that reports to a recorder, and a client of it.
func watched(t *testing.T) (*pvetest.Server, *recorder, *pve.Client) {
	t.Helper()

	r := &recorder{TB: t}
	s := pvetest.New(r)
	c := s.Client()

	return s, r, c
}

// A request PVE would not take is objected to though the call was answered: a call PVE does not have, a query parameter or a body field the call
// does not take, and a yes or a no in an address written as true or false. A numbered key, link0 of link[n], is taken.
func TestTheCannedServerObjectsToWhatPVEWouldRefuse(t *testing.T) {
	t.Parallel()

	s, r, c := watched(t)
	s.Answer("GET /cluster/resources", `[]`)
	s.Answer("GET /access/users", `[]`)
	s.Answer("POST /nodes/pve1/qemu/100/snapshot", `"UPID:pve1:00000001:00000001:6B2B0513:qmsnapshot:100:root@pam:"`)
	s.Answer("GET /version", `{"version":"9.3.1"}`)
	s.Answer("GET /nodes/pve1/teleport", `{}`)

	if _, err := c.GetClusterResources(t.Context(), pve.GetClusterResourcesOptions{Type: "vm"}); err != nil {
		t.Fatal(err)
	}
	if said := r.objected(); said != "" {
		t.Fatalf("a request PVE takes was objected to: %s", said)
	}
	s.Answer("POST /cluster/config", `"UPID:pve1:00000001:00000001:6B2B0513:clustercreate::root@pam:"`)
	send(t, s, http.MethodPost, "/cluster/config", `{"clustername":"lab","link0":"192.0.2.11","link1":"198.51.100.11"}`)
	if said := r.objected(); said != "" {
		t.Fatalf("numbered keys PVE takes were objected to: %s", said)
	}

	for _, sent := range []struct {
		method, path, body, says string
	}{
		{http.MethodGet, "/cluster/resources?colour=blue", "", `the query parameter "colour"`},
		{http.MethodGet, "/access/users?full=true", "", "only as 1 or 0"},
		{http.MethodPost, "/nodes/pve1/qemu/100/snapshot", `{"snapname":"a","colour":"blue"}`, `"colour" in its body`},
		{http.MethodPost, "/nodes/pve1/qemu/100/snapshot", `["a"]`, "not a JSON record"},
		{http.MethodPost, "/cluster/config", `{"clustername":"lab","links0":"192.0.2.11"}`, `"links0" in its body`},
		{http.MethodGet, "/nodes/pve1/teleport", "", "do not have"},
		{http.MethodGet, "/version?secret=1", "", "in the address"},
	} {
		send(t, s, sent.method, sent.path, sent.body)
		if said := r.objected(); !strings.Contains(said, sent.says) {
			t.Errorf("%s %s: the canned server said %q, want it to object with %q", sent.method, sent.path, said, sent.says)
		}
	}
}

// send makes a request of the canned server by hand, with its token, as the client would not: so that what it objects to can be sent.
func send(t *testing.T, s *pvetest.Server, method, path, body string) {
	t.Helper()

	tls, err := httpc.Certificate{Fingerprint: s.Fingerprint()}.TLS()
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, s.URL+"/api2/json"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "PVEAPIToken="+pvetest.Token)
	req.Header.Set("Content-Type", "application/json")

	res, err := (&http.Client{Transport: &http.Transport{TLSClientConfig: tls}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
}

// The token is sent as PVE takes one and never in the address; a login's ticket stands in for it, with the cross-site token beside a change.
func TestTheCannedServerHoldsTheTokenToPVEsWay(t *testing.T) {
	t.Parallel()

	s, r, _ := watched(t)
	s.Answer("GET /version", `{"version":"9.3.1"}`)
	tls, err := httpc.Certificate{Fingerprint: s.Fingerprint()}.TLS()
	if err != nil {
		t.Fatal(err)
	}

	other, err := pve.Connect(s.URL, "mcp@pve!read=4f6e1d2c-3b4a-5f6e-9e8a-1d2c3b4a5f6e", client.WithTLS(tls))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.GetVersion(t.Context()); err != nil {
		t.Fatal(err)
	}
	if said := r.objected(); !strings.Contains(said, "Authorization was") {
		t.Errorf("a token other than the canned one was not objected to: %q", said)
	}
}

// What a test is told: the calls made, in order, the last of one with what it carried, and an answer chosen by what a call was sent.
func TestTheCannedServerRecordsWhatItWasAsked(t *testing.T) {
	t.Parallel()

	s := pvetest.New(t)
	s.Answer("GET /cluster/resources", `[{"id":"qemu/100","type":"qemu","vmid":100}]`)
	s.AnswerWhen("GET /cluster/resources", "type", "storage", `[{"id":"storage/pve1/local","type":"storage","storage":"local"}]`)
	c := s.Client()

	all, err := c.GetClusterResources(t.Context(), pve.GetClusterResourcesOptions{})
	if err != nil || len(all.Answer) != 1 || all.Answer[0].Vmid != 100 {
		t.Errorf("every resource = %+v, %v", all.Answer, err)
	}
	storage, err := c.GetClusterResources(t.Context(), pve.GetClusterResourcesOptions{Type: "storage"})
	if err != nil || len(storage.Answer) != 1 || storage.Answer[0].Storage != "local" {
		t.Errorf("the storage = %+v, %v", storage.Answer, err)
	}

	if calls := s.Calls(); len(calls) != 2 || calls[0] != "GET /cluster/resources" {
		t.Errorf("Calls = %v", calls)
	}
	if last := s.Last("GET /cluster/resources"); last.Query.Get("type") != "storage" || len(s.Requests("GET /cluster/resources")) != 2 {
		t.Errorf("Last = %+v", last)
	}
}

// What PVE sends beside an answer's data reaches the client with it.
func TestAnAnswerCarriesWhatPVESendsBesideIt(t *testing.T) {
	t.Parallel()

	s := pvetest.New(t)
	s.AnswerWith("GET /nodes/pve1/network", `[{"iface":"vmbr0","type":"bridge"}]`, map[string]string{"changes": "+auto vmbr9\n"})
	c := s.Client()

	got, err := c.GetNodesByNodeNetwork(t.Context(), "pve1")
	if err != nil || len(got.Answer) != 1 || got.Answer[0].Iface != "vmbr0" {
		t.Errorf("the network = %+v, %v", got.Answer, err)
	}
}

// A task's id made for a test is one the client reads.
func TestATaskIDMadeForATestIsOnePVEWrites(t *testing.T) {
	t.Parallel()

	id := pvetest.UPID("pve1", "vzdump", "101", "root@pam!mcp", 0x6B2B0513)
	u, err := pve.ParseUPID(id)
	if err != nil || u.Node != "pve1" || u.Type != "vzdump" || u.ID != "101" || u.Started.Unix() != 0x6B2B0513 {
		t.Errorf("%s reads as %+v, %v", id, u, err)
	}
}

// A test that leaves a call unanswered, calls outside the API, or signs in wrong is told so: a login's cookie that is not the ticket handed out, or
// a change made with it and no cross-site token.
func TestTheCannedServerSaysWhereATestWentWrong(t *testing.T) {
	t.Parallel()

	s, r, _ := watched(t)
	s.Answer("GET /version", `{"version":"9.3.1"}`)
	s.Answer("POST /cluster/config", `"UPID:pve1:00000001:00000001:6B2B0513:clustercreate::root@pam:"`)
	signedIn := map[string]string{"Cookie": "PVEAuthCookie=" + pvetest.Ticket}

	for _, c := range []struct {
		method, path string
		header       map[string]string
		says         string
	}{
		{http.MethodGet, "/api2/json/nodes", map[string]string{"Authorization": "PVEAPIToken=" + pvetest.Token}, "the client called GET /nodes, which this test gave the canned server no answer for"},
		{http.MethodGet, "/elsewhere", map[string]string{"Authorization": "PVEAPIToken=" + pvetest.Token}, "the client called outside /api2/json"},
		{http.MethodGet, "/api2/json/version", map[string]string{"Cookie": "PVEAuthCookie=PVE:root@pam:forged"}, "the login's cookie was \"PVE:root@pam:forged\", not the ticket handed out"},
		{http.MethodPost, "/api2/json/cluster/config", signedIn, "needs its CSRF token beside it, and CSRFPreventionToken was \"\""},
	} {
		raw(t, s, c.method, c.path, c.header)
		if said := r.objected(); !strings.Contains(said, c.says) {
			t.Errorf("%s %s: the canned server said %q, want %q", c.method, c.path, said, c.says)
		}
	}

	raw(t, s, http.MethodPost, "/api2/json/cluster/config", map[string]string{"Cookie": "PVEAuthCookie=" + pvetest.Ticket, "CSRFPreventionToken": pvetest.CSRF})
	if said := r.objected(); strings.Count(said, "CSRF token") != 1 {
		t.Errorf("a change with the ticket and its cross-site token was objected to: %q", said)
	}
}

// raw makes a request of the canned server at a path of its own, with the headers given and nothing else.
func raw(t *testing.T, s *pvetest.Server, method, path string, header map[string]string) {
	t.Helper()

	tls, err := httpc.Certificate{Fingerprint: s.Fingerprint()}.TLS()
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, s.URL+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}

	res, err := (&http.Client{Transport: &http.Transport{TLSClientConfig: tls}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
}

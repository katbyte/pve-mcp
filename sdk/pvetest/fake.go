// Package pvetest is a canned Proxmox VE for tests: it answers the API calls a test tells it to and records what it was asked. Every request it gets
// is also held against the definitions sdk/pve is generated from - the call must be one the API has, and every parameter sent, in the query or the
// body, must be one that call takes - so a test that only meant to check an answer also proves the request was one the real server takes.
//
// The live suites are what prove the canned answers match a real server.
package pvetest

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/katbyte/go-kt/httpc"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pandorest/config"
	"github.com/katbyte/pandorest/definitions"
	"github.com/katbyte/pve-mcp/sdk/pandorest/workarounds"
	"github.com/katbyte/pve-mcp/sdk/pve"
)

// Token is the API token the canned server expects, in the shape PVE shows them: user@realm!name=secret, the secret a UUID.
const Token = "root@pam!mcp=0b9c1a2e-5f3d-4c7b-9e8a-1d2c3b4a5f6e" //nolint:gosec // G101: a made-up token the canned server takes, and no real one

// Ticket and CSRF are what the canned server's login hands out, when a test answers POST /access/ticket with them: a request sent with the ticket as
// its cookie needs no token, and one that changes something needs the CSRF token beside it, as on a real PVE.
const (
	Ticket = "PVE:root@pam:6B2B0513::c2lnbmVkIGJ5IHRoZSBjYW5uZWQgc2VydmVy"
	CSRF   = "6B2B0513:Y2FubmVkIGNyb3NzLXNpdGUgdG9rZW4"
)

// contentJSON is what the API's own answers are sent as.
const contentJSON = "application/json;charset=UTF-8"

// prefix is where PVE's API sits under its address.
const prefix = "/api2/json"

// Request is one call the canned server was sent.
type Request struct {
	Method string
	// Path is the call's path as sent, without /api2/json: /nodes/pve1/qemu
	Path  string
	Query url.Values
	// Body is what was sent with it, as it came
	Body string
	// ContentType is what the body was sent as
	ContentType string
}

// Sent is a value the request's JSON body carries, as JSON, or "" when it carries none.
func (r Request) Sent(name string) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(r.Body), &fields) != nil {
		return ""
	}

	return string(fields[name])
}

// Server is a canned PVE.
type Server struct {
	// URL is the address to give a client
	URL string

	tb          testing.TB
	defs        *definitions.Service
	certificate *x509.Certificate

	mu           sync.Mutex
	unauthorized bool
	answers      map[string]answer
	then         map[string]func(Request)
	seen         []Request
	// failAt is the request, counted in seen from 1, that fails with failWith; 0 is none
	failAt   int
	failWith string
}

// Saved is what a canned server answered and had been asked when Save was called, for Restore to go back to.
type Saved struct {
	answers map[string]answer
	then    map[string]func(Request)
	seen    []Request
}

// Seen is how many requests the server had been sent when it was saved.
func (v Saved) Seen() int { return len(v.seen) }

// Save keeps what the server answers now and what it has been asked, so a test can try one call many ways from the same start.
func (s *Server) Save() Saved {
	s.mu.Lock()
	defer s.mu.Unlock()

	return Saved{answers: maps.Clone(s.answers), then: maps.Clone(s.then), seen: slices.Clone(s.seen)}
}

// Restore goes back to what Save kept, forgetting the requests since, and fails no request.
func (s *Server) Restore(v Saved) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.answers, s.then, s.seen = maps.Clone(v.answers), maps.Clone(v.then), slices.Clone(v.seen)
	s.failAt, s.failWith = 0, ""
}

// FailNext fails the nth request from now, counting from 1, as PVE fails a call it could not do, with message: what it would have done is not done.
// The requests before and after it are answered as set.
func (s *Server) FailNext(n int, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.failAt, s.failWith = len(s.seen)+n, message
}

// answer is what a call is answered with.
type answer struct {
	status int
	body   string
}

// loaded reads the definitions once for every canned server in a test binary.
var loaded = sync.OnceValues(func() (*definitions.Service, error) {
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		return nil, errors.New("where this package is on disk could not be told")
	}

	svc, _ := config.Find(workarounds.Services, workarounds.Service)
	svc, err := svc.In(filepath.Join(filepath.Dir(here), "..", "..")).Resolve()
	if err != nil {
		return nil, err
	}

	return definitions.Load(svc.Path(svc.Definitions))
})

// New starts a canned PVE, closed when the test ends. It answers nothing until told to (Answer, Fail): a call with no answer fails the test.
func New(tb testing.TB) *Server {
	tb.Helper()

	defs, err := loaded()
	if err != nil {
		tb.Fatalf("reading the API definitions: %v", err)
	}
	s := &Server{tb: tb, defs: defs, answers: map[string]answer{}}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	// a client that refuses the certificate is what some tests are about, and the server would log each one
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	tb.Cleanup(srv.Close)
	s.URL = srv.URL
	s.certificate = srv.Certificate()

	return s
}

// Fingerprint is the SHA-256 fingerprint of the certificate the canned server shows, as PVE's dashboard writes one: AA:BB:...
func (s *Server) Fingerprint() string {
	sum := sha256.Sum256(s.certificate.Raw)

	return httpc.Fingerprint(sum[:])
}

// CertificatePEM is the certificate the canned server shows, as a file of it holds it: for a test of --ca-file.
func (s *Server) CertificatePEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.certificate.Raw})
}

// Client is a client for the canned server, with its token, which knows the server by its certificate's fingerprint as a real one is known.
func (s *Server) Client() *pve.Client {
	s.tb.Helper()

	tls, err := httpc.Certificate{Fingerprint: s.Fingerprint()}.TLS()
	if err != nil {
		s.tb.Fatal(err)
	}
	c, err := pve.Connect(s.URL, Token, client.WithTLS(tls))
	if err != nil {
		s.tb.Fatal(err)
	}

	return c
}

// Answer makes a call - a method and a path without /api2/json, as sent, "GET /nodes/pve1/qemu" - answer 200 with the JSON given, wrapped as PVE
// wraps every answer, {"data": ...}.
func (s *Server) Answer(call, data string) {
	s.set(call, answer{status: http.StatusOK, body: `{"data":` + data + `}`})
}

// AnswerWith is Answer with more beside the data, as PVE answers a few calls: a node's network with the changes waiting to be applied, as changes.
func (s *Server) AnswerWith(call, data string, beside map[string]string) {
	var body strings.Builder
	body.WriteString(`{"data":` + data)
	for _, k := range slices.Sorted(maps.Keys(beside)) {
		v, _ := json.Marshal(beside[k])
		body.WriteString(`,"` + k + `":` + string(v))
	}
	s.set(call, answer{status: http.StatusOK, body: body.String() + "}"})
}

// AnswerWhen is Answer for a call sent a query parameter with a value. A call that matches no such answer falls back to the call's own.
func (s *Server) AnswerWhen(call, param, value, data string) {
	s.set(call+"\x00"+param+"="+value, answer{status: http.StatusOK, body: `{"data":` + data + `}`})
}

// Fail makes a call answer as PVE does when it refuses one: the status, and what went wrong in the body.
func (s *Server) Fail(call string, status int, message string) {
	s.set(call, answer{status: status, body: refusal(message, nil)})
}

// FailWhen is Fail for a call sent a query parameter with a value.
func (s *Server) FailWhen(call, param, value string, status int, message string) {
	s.set(call+"\x00"+param+"="+value, answer{status: status, body: refusal(message, nil)})
}

// Refuse makes a call answer as PVE does to values it will not take: 400, and why for each.
func (s *Server) Refuse(call string, why map[string]string) {
	s.set(call, answer{status: http.StatusBadRequest, body: refusal("Parameter verification failed.", why)})
}

// Unauthorized makes every call answer as PVE does to a token it does not take, whatever was set for it and whatever token was sent.
func (s *Server) Unauthorized() {
	s.mu.Lock()
	s.unauthorized = true
	s.mu.Unlock()
	s.set("*", answer{status: http.StatusUnauthorized, body: `{"data":null}`})
}

// refusal is a body of PVE's for a call it refused.
func refusal(message string, why map[string]string) string {
	body := map[string]any{"data": nil, "message": message + "\n"}
	if len(why) > 0 {
		body["errors"] = why
	}
	out, _ := json.Marshal(body)

	return string(out)
}

func (s *Server) set(key string, a answer) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.answers[key] = a
}

// Then has the canned server do something when a call is made, before it answers: change what another call answers from then on, which is how a write
// comes to be read back. A nil do is nothing more to be done.
func (s *Server) Then(call string, do func(Request)) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.then == nil {
		s.then = map[string]func(Request){}
	}
	s.then[call] = do
}

// Requests are the calls made of one kind, in order.
func (s *Server) Requests(call string) []Request {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []Request
	for _, r := range s.seen {
		if r.Method+" "+r.Path == call {
			out = append(out, r)
		}
	}

	return out
}

// Last is the most recent call made of one kind; it fails the test when there was none.
func (s *Server) Last(call string) Request {
	s.tb.Helper()

	made := s.Requests(call)
	if len(made) == 0 {
		s.tb.Fatalf("%s was never called", call)
	}

	return made[len(made)-1]
}

// Calls is every call made, in order, as "METHOD /path".
func (s *Server) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]string, 0, len(s.seen))
	for _, r := range s.seen {
		out = append(out, r.Method+" "+r.Path)
	}

	return out
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.tb.Errorf("%s %s: its body could not be read: %v", r.Method, r.URL.Path, err)
	}
	path, inAPI := strings.CutPrefix(r.URL.Path, prefix)
	if !inAPI {
		s.tb.Errorf("%s %s: the client called outside %s", r.Method, r.URL.Path, prefix)
	}
	req := Request{Method: r.Method, Path: path, Query: r.URL.Query(), Body: string(body), ContentType: r.Header.Get("Content-Type")}
	call := req.Method + " " + req.Path
	s.check(r, req)

	// a request made to fail does nothing, so what follows it is not done either
	s.mu.Lock()
	failing := s.failAt == len(s.seen)+1
	do := s.then[call]
	s.mu.Unlock()
	if do != nil && !failing {
		do(req)
	}

	s.mu.Lock()
	s.seen = append(s.seen, req)
	if failing {
		message := s.failWith
		s.mu.Unlock()
		w.Header().Set("Content-Type", contentJSON)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(refusal(message, nil)))

		return
	}
	a, answered := s.answers[call]
	// an answer for what this call was sent comes before the call's own; when two parameters each have one, the first by name does, so a test gets
	// the same answer every run
	names := make([]string, 0, len(req.Query))
	for param := range req.Query {
		names = append(names, param)
	}
	slices.Sort(names)
	for _, param := range slices.Backward(names) {
		for _, value := range req.Query[param] {
			if given, ok := s.answers[call+"\x00"+param+"="+value]; ok {
				a, answered = given, true
			}
		}
	}
	if everything, ok := s.answers["*"]; ok {
		a, answered = everything, true
	}
	s.mu.Unlock()

	if !answered {
		s.tb.Errorf("the client called %s, which this test gave the canned server no answer for", call)
		http.NotFound(w, r)

		return
	}
	w.Header().Set("Content-Type", contentJSON)
	w.WriteHeader(a.status)
	_, _ = w.Write([]byte(a.body))
}

// check holds a request against the API's definitions and the rules a client keeps.
func (s *Server) check(r *http.Request, req Request) {
	call := req.Method + " " + req.Path

	s.mu.Lock()
	anyToken := s.unauthorized
	s.mu.Unlock()
	cookie, _ := r.Cookie("PVEAuthCookie")
	switch {
	case call == "POST /access/ticket" || anyToken:
		// logging in needs nothing, and a server that refuses every token does not care which was sent
	case cookie != nil:
		if cookie.Value != Ticket {
			s.tb.Errorf("%s: the login's cookie was %q, not the ticket handed out", call, cookie.Value)
		}
		if got := r.Header.Get("Csrfpreventiontoken"); r.Method != http.MethodGet && got != CSRF {
			s.tb.Errorf("%s: a change made with a login's ticket needs its CSRF token beside it, and CSRFPreventionToken was %q", call, got)
		}
	default:
		if got := r.Header.Get("Authorization"); got != "PVEAPIToken="+Token {
			s.tb.Errorf("%s: the token is sent as PVE takes one, PVEAPIToken=..., and Authorization was %q", call, got)
		}
	}
	if strings.Contains(r.URL.RawQuery, "secret") || strings.Contains(r.URL.RawQuery, Token[strings.Index(Token, "=")+1:]) {
		s.tb.Errorf("%s: the token was sent in the address, which puts it in logs", call)
	}

	// matched as sent, so a parameter holding a slash, which the client sends as %2F, is one segment as PVE reads it
	escaped, _ := strings.CutPrefix(r.URL.EscapedPath(), prefix)
	op := s.operation(req.Method, prefix+escaped)
	if op == nil {
		s.tb.Errorf("the client called %s, which the API definitions (PVE %s) do not have", call, s.defs.APIVersion)

		return
	}

	takes := make([]string, 0, len(op.Options))
	for i := range op.Options {
		if op.Options[i].In == definitions.InQuery {
			takes = append(takes, op.Options[i].Name)
		}
	}
	for name, values := range req.Query {
		if !slices.Contains(takes, name) {
			s.tb.Errorf("%s was sent the query parameter %q, which the API definitions do not give it (it takes %s)", call, name, strings.Join(takes, ", "))
		}
		// PVE refuses a yes or a no in an address written any way but 1 or 0
		if slices.Contains(values, "true") || slices.Contains(values, "false") {
			s.tb.Errorf("%s was sent %s=%s, and PVE takes a yes or a no in an address only as 1 or 0", call, name, values[0])
		}
	}

	if req.Body == "" {
		return
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal([]byte(req.Body), &sent); err != nil {
		s.tb.Errorf("%s was sent a body that is not a JSON record: %v", call, err)

		return
	}
	fields := s.bodyFields(op)
	for name := range sent {
		if !slices.Contains(fields, name) && !slices.Contains(fields, numbered(name)) {
			s.tb.Errorf("%s was sent %q in its body, which the API definitions do not give it (it takes %s)", call, name, strings.Join(fields, ", "))
		}
	}
}

// numbered is the name a numbered key is described by, link[n] for link0, or "" for a name with no number at its end.
func numbered(name string) string {
	stem := strings.TrimRight(name, "0123456789")
	if stem == name || stem == "" {
		return ""
	}

	return stem + definitions.NumberedMark
}

// bodyFields are the names a call's body takes, a run of numbered keys as the description writes it: link[n].
func (s *Server) bodyFields(op *definitions.Operation) []string {
	if op.Request == nil {
		return nil
	}
	model := s.defs.Models()[op.Request.Type.ReferenceName]
	if model == nil {
		return nil
	}

	out := make([]string, 0, len(model.Fields))
	for _, f := range model.Fields {
		out = append(out, f.JSONName)
	}

	return out
}

// operation is the API operation a method and a path as sent belong to: the one whose path matches segment for segment, a placeholder standing for
// any one segment, and the one with the fewest placeholders when several do.
func (s *Server) operation(method, path string) *definitions.Operation {
	sent := strings.Split(strings.Trim(path, "/"), "/")

	var (
		found *definitions.Operation
		fewer = -1
	)
	for _, op := range s.defs.Operations() {
		if op.Method != method {
			continue
		}
		template := strings.Split(strings.Trim(op.Path, "/"), "/")
		if len(template) != len(sent) {
			continue
		}

		placeholders, matches := 0, true
		for i, segment := range template {
			switch {
			case strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}"):
				placeholders++
			case segment != sent[i]:
				matches = false
			default:
			}
		}
		if matches && (fewer < 0 || placeholders < fewer) {
			found, fewer = op, placeholders
		}
	}

	return found
}

// UPID is a task's id as PVE writes one, for a node, a kind of task, what it is about, who started it and when, in seconds since 1970.
func UPID(node, kind, id, user string, started int64) string {
	return fmt.Sprintf("UPID:%s:%08X:%08X:%08X:%s:%s:%s:", node, 1234, 5678, started, kind, id, user)
}

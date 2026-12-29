package pve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/katbyte/go-kt/version"
	"github.com/katbyte/pandorest/client"
)

// service is what is Proxmox VE's own about being talked to. This file is written by hand, beside the generated ones.
var service = client.Service{
	Name:      "Proxmox VE",
	UserAgent: "pve-mcp/" + version.Version,
	Example:   "https://pve1.example.net:8006",
	// a login's ticket and its cross-site token are as good as a password while they last
	SecretHeaders:  []string{"CSRFPreventionToken", "Cookie"},
	SecretNames:    []string{"ticket", "CSRFPreventionToken", "value", "password", "new-password"},
	RedirectAdvice: "set the server to the address PVE itself answers on, https://<host>:8006",
	Messages:       errorMessages,
	Note:           note,
	AnswerIn:       "data",
}

// Port is where PVE answers its API unless it is told otherwise.
const Port = "8006"

// Address is a server as it may be given, a host name alone, a host and port, or a whole address, made the address PVE answers its API at:
// https on port 8006 unless it says otherwise.
func Address(server string) (string, error) {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	if server == "" {
		return "", errors.New("no server is given: give the address PVE answers on, e.g. pve1.example.net or https://pve1.example.net:8006")
	}
	if !strings.Contains(server, "://") {
		server = "https://" + server
	}

	u, err := url.Parse(server)
	if err != nil {
		return "", fmt.Errorf("%q is not an address: %w", server, err)
	}
	// PVE serves its API on https alone, and a token sent over http can be read by anything on the way
	if u.Scheme != "https" {
		return "", fmt.Errorf("%q: PVE answers on https, not %s", server, u.Scheme)
	}
	if u.Hostname() == "" {
		return "", fmt.Errorf("%q names no host", server)
	}
	if u.Port() == "" {
		u.Host = net.JoinHostPort(u.Hostname(), Port)
	}
	// the API is under /api2/json, which every call's path already holds
	u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/api2/json"), "/")

	return u.String(), nil
}

// Token is an API token as it may be given, with or without the PVEAPIToken= the header carries it under, as PVE writes it: user@realm!name=secret.
// A token written as PBS writes one, with a colon before the secret, is refused by name: PVE would only say it is not valid.
func Token(token string) (string, error) {
	token = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(token), "PVEAPIToken="))
	id, secret, ok := strings.Cut(token, "=")

	switch {
	case token == "":
		return "", errors.New("no API token is given: make one in PVE under Datacenter, Permissions, API Tokens, and give it as user@realm!name=secret")
	case !ok && strings.Contains(afterBang(token), ":"):
		return "", errors.New("the API token is written the way Proxmox Backup Server writes one, with a colon before the secret: PVE's is user@realm!name=secret")
	case !ok || secret == "" || !strings.Contains(id, "@") || !strings.Contains(id, "!"):
		return "", errors.New("the API token is not written as PVE shows one: user@realm!name=secret")
	default:
		return token, nil
	}
}

// afterBang is what a token has after the ! that ends its user, or nothing when it has none.
func afterBang(token string) string {
	_, after, _ := strings.Cut(token, "!")

	return after
}

// Connect returns a client for the PVE at server, which may be a host name alone, that sends the API token it is given. A token is made in PVE
// under Datacenter, Permissions, API Tokens.
func Connect(server, token string, opts ...client.Option) (*Client, error) {
	address, err := Address(server)
	if err != nil {
		return nil, err
	}
	token, err = Token(token)
	if err != nil {
		return nil, err
	}

	return New(address, token, opts...)
}

// Login returns a client for the PVE at server that has logged in as a user with a password, which is how a first API token is come by: PVE makes
// tokens for a user who is logged in. The login lasts two hours.
func Login(ctx context.Context, server, user, password string, opts ...client.Option) (*Client, error) {
	address, err := Address(server)
	if err != nil {
		return nil, err
	}

	var t ticket
	c, err := service.New(address, &t, append(slices.Clip(opts), client.WithSecrets(password))...)
	if err != nil {
		return nil, err
	}

	pve := &Client{Client: c}
	res, err := pve.PostAccessTicket(ctx, PostAccessTicketRequest{Username: user, Password: password})
	if err != nil {
		return nil, fmt.Errorf("logging in to %s as %s: %w", address, user, err)
	}
	if res.Ticket == "" {
		return nil, fmt.Errorf("logging in to %s as %s: PVE answered with no ticket", address, user)
	}
	t.cookie, t.csrf = res.Ticket, res.CSRFPreventionToken

	return pve, nil
}

// ticket is a login's: sent as the cookie PVE sets, and with the token it asks for beside every request that is not a read.
type ticket struct {
	cookie, csrf string
}

func (t *ticket) Authorize(req *http.Request) {
	if t.cookie == "" {
		return
	}

	req.AddCookie(&http.Cookie{Name: "PVEAuthCookie", Value: t.cookie}) //nolint:gosec // G124: a cookie sent with a request carries its name and value alone
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		req.Header.Set("Csrfpreventiontoken", t.csrf)
	}
}

// refusal is how PVE says a call went wrong: what in message, and for each value it would not take, why, in errors.
type refusal struct {
	Message string            `json:"message"`
	Errors  map[string]string `json:"errors"`
}

// errorMessages reads what PVE said went wrong out of a refusal's body, or nothing when the body is not one of its refusals.
func errorMessages(body []byte) []string {
	var said refusal
	if err := json.Unmarshal(body, &said); err != nil {
		return nil
	}

	var out []string
	if m := strings.TrimSpace(said.Message); m != "" {
		out = append(out, m)
	}
	names := make([]string, 0, len(said.Errors))
	for name := range said.Errors {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		out = append(out, name+": "+strings.TrimSpace(said.Errors[name]))
	}

	return out
}

// note says what is known of a refusal on a PVE: whose fault a 401 is, and what a 403 wants.
func note(f client.Failure) string {
	switch {
	case f.StatusCode == http.StatusUnauthorized && f.Credentialed:
		return "the API token was refused: it is wrong, was deleted, or has expired"
	case f.StatusCode == http.StatusUnauthorized:
		return "this needs an API token: make one in PVE under Datacenter, Permissions, API Tokens"
	case f.StatusCode == http.StatusForbidden:
		return "the API token may not do this: a token with privilege separation has only the permissions given to it, and never more than its user's"
	default:
		return ""
	}
}

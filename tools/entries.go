package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"

	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
)

// What PVE keeps by name under one path, such as users, roles, metric servers and notification targets, read, changed and removed the same way.

// entries is a list PVE keeps at path, each entry's settings as text by PVE's names, by its id key.
func entries(ctx context.Context, r *registry, path, key string) (map[string]map[string]string, error) {
	var raw []map[string]json.RawMessage
	if err := readCall(ctx, r.pve, path, &raw); err != nil {
		return nil, err
	}

	return byName(raw, key), nil
}

// entryAt is the one entry at path, with the digest a change to it sends back.
func entryAt(ctx context.Context, r *registry, path string) (map[string]string, error) {
	var raw map[string]json.RawMessage
	if err := readCall(ctx, r.pve, path, &raw); err != nil {
		return nil, err
	}

	return settingsOf(raw), nil
}

// entryIn is the entry with id of the list at path, read from it alone, or nil when the list has none: PVE says "none" differently for each kind,
// and a list says it the same way for all.
func entryIn(ctx context.Context, r *registry, path, key, id string) (map[string]string, error) {
	all, err := entries(ctx, r, path, key)
	if err != nil || all[id] == nil {
		return nil, err
	}

	return entryAt(ctx, r, path+"/"+url.PathEscape(id))
}

// changeEntry changes the entry at path, read as have, by what differs from it, sent with the digest it was read with and the lists among it as
// lists. Nothing is sent when nothing differs, which is noted, or on a dry run.
func (c *changed) changeEntry(ctx context.Context, r *registry, what, path string, have, given map[string]string, remove []string, lists ...string) (sent bool, err error) {
	if len(given) == 0 && len(remove) == 0 {
		return false, errors.New("give settings to set or remove to take away")
	}

	send, err := c.changesTo(have, given, remove)
	switch {
	case err != nil:
		return false, err
	case len(send) == 0:
		c.noted("nothing needed doing: the %s is already as asked", what)

		return false, nil
	case c.DryRun:
		return false, nil
	}

	withDigest(send, have)
	if err := settingsCall(ctx, r.pve, http.MethodPut, path, sdnBody(send, lists...), nil); err != nil {
		return false, fmt.Errorf("changing the %s: %w", what, err)
	}

	return true, nil
}

// deleteCall removes what is at path, with what PVE takes for it in the query, as a removal sends no body.
func deleteCall(ctx context.Context, c *pve.Client, path string, query url.Values) error {
	return deleteInto(ctx, c, path, query, nil)
}

// deleteInto is deleteCall reading the answer into the value given, when one is: the task a removal that takes a while starts.
func deleteInto(ctx context.Context, c *pve.Client, path string, query url.Values, into any) error {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	req, err := c.Client.NewRequest(ctx, client.RequestOptions{ExpectedStatusCodes: []int{http.StatusOK}, HTTPMethod: http.MethodDelete, Path: "/api2/json" + path})
	if err != nil {
		return err
	}
	resp, err := req.Execute(ctx)
	if err != nil || into == nil {
		return err
	}

	return resp.Unmarshal(into)
}

// nodeInCluster is an error unless the cluster has a node of that name.
func nodeInCluster(ctx context.Context, r *registry, name string) error {
	res, err := r.pve.GetNodes(ctx)
	if err != nil {
		return fmt.Errorf("listing the nodes: %w", err)
	}
	if !slices.ContainsFunc(res.Answer, func(n pve.GetNodesAnswer) bool { return n.Node == name }) {
		return fmt.Errorf("there is no node %q in the cluster", name)
	}

	return nil
}

// newSecretFile is a new file only its owner can read, opened before PVE makes a secret it shows only once, so that secret goes there and never
// into the chat; an existing file is refused rather than written over.
func newSecretFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: the caller names the file the secret goes to
	if err != nil {
		return nil, fmt.Errorf("the secret file: %w", err)
	}

	return f, nil
}

// secretWritten puts the secret in its file and closes it, or removes the file when there is no secret, PVE having refused to make one.
func secretWritten(f *os.File, secret string) error {
	if secret == "" {
		_ = f.Close()

		return os.Remove(f.Name())
	}
	if _, err := f.WriteString(secret + "\n"); err != nil {
		_ = f.Close()

		return fmt.Errorf("writing the secret to %s: %w", f.Name(), err)
	}

	return f.Close()
}

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
)

// What the tools that make and change things share: settings sent by PVE's own names, a secret read from a file, and a task followed to its end.

// settingsCall sends settings to PVE by its own names for them, each as text, and reads the answer into the value given, when one is. The client's
// records cannot do this: a record leaves out a setting of 0, which is often the one asked for (no swap, no ballooning), and has no field for a
// setting PVE takes that its description leaves out. PVE refuses a setting it does not take, by name, and that refusal is passed on.
func settingsCall(ctx context.Context, c *pve.Client, method, path string, settings, into any) error {
	req, err := c.Client.NewRequest(ctx, client.RequestOptions{ContentType: "application/json", ExpectedStatusCodes: []int{http.StatusOK}, HTTPMethod: method, Path: "/api2/json" + path})
	if err != nil {
		return err
	}
	if err := req.Marshal(settings); err != nil {
		return err
	}

	resp, err := req.Execute(ctx)
	if err != nil || into == nil {
		return err
	}

	return resp.Unmarshal(into)
}

// readCall reads an answer whole into the value given, for a read the client's records leave settings out of.
func readCall(ctx context.Context, c *pve.Client, path string, into any) error {
	req, err := c.Client.NewRequest(ctx, client.RequestOptions{ExpectedStatusCodes: []int{http.StatusOK}, HTTPMethod: http.MethodGet, Path: "/api2/json" + path})
	if err != nil {
		return err
	}
	resp, err := req.Execute(ctx)
	if err != nil {
		return err
	}

	return resp.Unmarshal(into)
}

// secretSettings are the settings that hold a password, token or key, which are never taken in settings: what a tool is given is kept in the chat.
var secretSettings = []string{"password", "cipassword", "token", "client-key", "secret"}

// merged is a tool's settings with what it was given beside them; a setting given both ways is refused, as is one that holds a password.
func merged(settings, given map[string]string) (map[string]string, error) {
	out := maps.Clone(given)
	if out == nil {
		out = map[string]string{}
	}
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		key := strings.ToLower(strings.TrimSpace(name))
		switch {
		case key == "":
			return nil, errors.New("settings has a setting with no name")
		case slices.Contains(secretSettings, key):
			return nil, fmt.Errorf("settings holds %s, a secret: put it in a file and give the tool's file for it, as password_file, as what a tool is given is kept in the chat", key)
		case key == "delete" || key == "digest":
			return nil, fmt.Errorf("settings holds %s, which the tool sends itself: give remove to take settings away", key)
		case out[key] != "":
			return nil, fmt.Errorf("%s is given in settings and by its own argument: give it once", key)
		}
		out[key] = settings[name]
	}

	return out, nil
}

// changesTo is what to send PVE to make settings read as now into what is asked: each setting given that differs, and each one to take away that is
// there, as delete. Each is said with what it was, and nothing to send means nothing needed doing.
func (c *changed) changesTo(now, settings map[string]string, remove []string) (map[string]string, error) {
	send := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(settings)) {
		was, had := now[k]
		switch {
		case had && was == settings[k], !had && settings[k] == "":
		case settings[k] == "":
			send[k] = ""
			c.did("would empty %s, which is %s", "emptied %s, which was %s", k, was)
		case had:
			send[k] = settings[k]
			c.did("would set %s from %s to %s", "set %s from %s to %s", k, was, settings[k])
		default:
			send[k] = settings[k]
			c.did("would set %s to %s", "set %s to %s", k, settings[k])
		}
	}

	removing := []string{}
	for _, k := range remove {
		k = strings.ToLower(strings.TrimSpace(k))
		if _, had := now[k]; !had || k == "digest" || slices.Contains(removing, k) {
			continue
		}
		if _, set := settings[k]; set {
			return nil, fmt.Errorf("%s is both set and taken away: do one", k)
		}
		removing = append(removing, k)
		c.did("would take away %s, which is %s", "took away %s, which was %s", k, now[k])
	}
	if len(removing) > 0 {
		send["delete"] = strings.Join(removing, ",")
	}

	return send, nil
}

// withDigest adds to a change the digest of the settings it was worked out from, so one made by someone else since is refused rather than
// overwritten.
func withDigest(send, now map[string]string) {
	if now["digest"] != "" {
		send["digest"] = now["digest"]
	}
}

// settingsOf is an answer's settings as text, by PVE's names, each as a change to it is written: a list as its items between semicolons, and a group
// of settings as name=value between commas.
func settingsOf(raw map[string]json.RawMessage) map[string]string {
	out := make(map[string]string, len(raw))
	for name, value := range raw {
		out[name] = settingText(value)
	}

	return out
}

// settingText is one setting as text: see settingsOf.
func settingText(raw json.RawMessage) string {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		items := make([]string, 0, len(list))
		for _, v := range list {
			items = append(items, settingText(v))
		}

		return strings.Join(items, ";")
	}

	var group map[string]json.RawMessage
	if json.Unmarshal(raw, &group) == nil && group != nil {
		parts := make([]string, 0, len(group))
		for _, k := range slices.Sorted(maps.Keys(group)) {
			parts = append(parts, k+"="+settingText(group[k]))
		}

		return strings.Join(parts, ",")
	}

	return text(raw)
}

// passwordFrom is the password a file holds, and a note when the file is open to more than its owner.
func passwordFrom(path string) (password, note string, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", "", fmt.Errorf("the password file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > 1024 {
		return "", "", fmt.Errorf("%s is not a file holding a password alone", path)
	}
	text, err := os.ReadFile(path) //nolint:gosec // G304: the caller names the file, and only a password on one line is taken from it
	if err != nil {
		return "", "", fmt.Errorf("the password file: %w", err)
	}
	if password = strings.TrimRight(string(text), "\r\n"); password == "" || strings.ContainsAny(password, "\r\n") {
		return "", "", fmt.Errorf("%s does not hold a password alone, on one line", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		note = fmt.Sprintf("the password file %s can be read by others on this machine: chmod 600 it, or remove it now PVE holds the password", path)
	}

	return password, note, nil
}

// followTask waits for a task a change started, and is an error when it ended without doing what it was for, in PVE's words.
func followTask(ctx context.Context, r *registry, upid *string, what string, wait int, def time.Duration) (*taskRow, error) {
	if upid == nil || *upid == "" {
		return nil, fmt.Errorf("%s: the PVE did not say which task it started", what)
	}

	row, err := waitForTask(ctx, r, *upid, mcpregistry.WaitFor(min(wait, 600), def))
	if err != nil {
		return &row, err
	}
	if row.Ended != "" && !row.OK {
		return &row, fmt.Errorf("%s: the task ended %s; task_log with upid %s says why", what, row.Status, row.UPID)
	}

	return &row, nil
}

// stillRunning notes a task the wait was over before.
func (c *changed) stillRunning(task *taskRow) {
	if task != nil && task.Ended == "" {
		c.noted("the task was still running when the wait was over: task_get follows it")
	}
}

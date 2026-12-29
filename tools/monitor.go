package tools

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// What the cluster tells the world about itself: the metric servers it sends its numbers to, and where its notifications go and which go where.

// metricServerRow is a server the cluster sends its numbers to: how busy its nodes, guests and storages are.
type metricServerRow struct {
	ID       string            `json:"id"`
	Type     string            `json:"type"               jsonschema:"graphite, influxdb or opentelemetry"`
	Server   string            `json:"server"             jsonschema:"its address"`
	Port     int64             `json:"port"`
	Enabled  bool              `json:"enabled"`
	Settings map[string]string `json:"settings,omitempty" jsonschema:"its other settings by PVE's names, as metric_server_update takes them; a token is never shown"`
}

// metricServers are the metric servers by id, each with its settings.
func metricServers(ctx context.Context, r *registry) ([]metricServerRow, error) {
	all, err := entries(ctx, r, "/cluster/metrics/server", "id")
	if err != nil {
		return nil, fmt.Errorf("listing the metric servers: %w", err)
	}
	rows := make([]metricServerRow, 0, len(all))
	for _, id := range slices.Sorted(maps.Keys(all)) {
		s, err := entryAt(ctx, r, "/cluster/metrics/server/"+url.PathEscape(id))
		if err != nil {
			return nil, fmt.Errorf("reading the metric server %s: %w", id, err)
		}
		port, _ := strconv.ParseInt(s["port"], 10, 64)
		row := metricServerRow{ID: id, Type: s["type"], Server: s["server"], Port: port, Enabled: s["disable"] != "1", Settings: s}
		for _, k := range []string{"id", "type", "server", "port", "disable", "digest", "token"} {
			delete(row.Settings, k)
		}
		rows = append(rows, row)
	}

	return rows, nil
}

// metricServer is one metric server, or an error naming where they are listed when there is none of that id.
func metricServer(ctx context.Context, r *registry, id string) (*metricServerRow, error) {
	all, err := metricServers(ctx, r)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(all, func(m metricServerRow) bool { return m.ID == id }); i >= 0 {
		return &all[i], nil
	}

	return nil, missing{fmt.Errorf("there is no metric server %q: metric_server_list lists them", id)}
}

// fromFile is a secret setting read from a file, with the change said and a note for a file others can read; nothing when no file is named.
func (c *changed) fromFile(send map[string]string, name, file string) error {
	if file == "" {
		return nil
	}
	secret, note, err := passwordFrom(file)
	if err != nil {
		return err
	}
	send[name] = secret
	c.noted("%s", note)
	c.did("would set its %s to the one in %s", "set its %s to the one in %s", name, file)

	return nil
}

func registerMetricTools(r *registry) {
	type metricServerOut struct {
		changed
		Server *metricServerRow `json:"server,omitempty" jsonschema:"the metric server once made or changed; none on a dry run"`
	}
	type metricServerListOut struct {
		Servers []metricServerRow `json:"servers" jsonschema:"by id"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "metric_server_list",
		Description: "List the servers the cluster sends its numbers to, how busy its nodes, guests and storages are: Graphite, InfluxDB and OpenTelemetry ones, with their settings. A token is never shown.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpregistry.PageIn) (*mcp.CallToolResult, metricServerListOut, error) {
		rows, err := metricServers(ctx, r)
		var out metricServerListOut
		out.Servers, out.PageOut = mcpregistry.Page(rows, in)

		return nil, out, err
	})

	type metricServerCreateIn struct {
		ID        string            `json:"id"                   jsonschema:"its name here"`
		Type      string            `json:"type"                 jsonschema:"graphite, influxdb or opentelemetry"`
		Server    string            `json:"server"               jsonschema:"its address"`
		Port      int64             `json:"port"                 jsonschema:"its port: 2003 for graphite, 8089 for influxdb over udp, 8086 over http"`
		Settings  map[string]string `json:"settings,omitempty"   jsonschema:"its other settings by PVE's names: {\"influxdbproto\": \"https\", \"organization\": \"lab\", \"bucket\": \"pve\"}"`
		TokenFile string            `json:"token_file,omitempty" jsonschema:"for influxdb over http, a file on this machine holding its token on one line, kept out of the chat"`
		DryRun    bool              `json:"dry_run,omitempty"    jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "metric_server_create",
		Description: "Have the cluster send its numbers to a Graphite, InfluxDB or OpenTelemetry server; an InfluxDB token is read from a file and never answered. A metric server of that id already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in metricServerCreateIn) (*mcp.CallToolResult, metricServerOut, error) {
		out := metricServerOut{Changes: []string{}, DryRun: in.DryRun}
		if !slices.Contains([]string{"graphite", "influxdb", "opentelemetry"}, in.Type) {
			return nil, out, fmt.Errorf("type %q is not graphite, influxdb or opentelemetry", in.Type)
		}
		switch have, err := metricServer(ctx, r, in.ID); {
		case err == nil:
			out.Server = have
			out.noted("nothing needed doing: there is a metric server %s already; metric_server_update changes it", in.ID)

			return nil, out, nil
		case !isMissing(err):
			return nil, out, err
		}
		send, err := merged(in.Settings, map[string]string{"type": in.Type, "server": in.Server, "port": strconv.FormatInt(in.Port, 10)})
		if err != nil {
			return nil, out, err
		}

		out.did("would send the cluster's numbers to the %s server %s:%d as %s", "sent the cluster's numbers to the %s server %s:%d as %s", in.Type, in.Server, in.Port, in.ID)
		if err := out.fromFile(send, "token", in.TokenFile); err != nil || in.DryRun {
			return nil, out, err
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/metrics/server/"+url.PathEscape(in.ID), send, nil); err != nil {
			return nil, out, fmt.Errorf("adding the metric server %s: %w", in.ID, err)
		}
		out.Server, err = metricServer(ctx, r, in.ID)

		return nil, out, err
	})

	type metricServerUpdateIn struct {
		ID        string            `json:"id"                   jsonschema:"its id, as metric_server_list gives it"`
		Settings  map[string]string `json:"settings,omitempty"   jsonschema:"settings to set by PVE's names, as server, port, or disable as 1 or 0"`
		Remove    []string          `json:"remove,omitempty"     jsonschema:"settings to take away, which puts PVE's default back"`
		TokenFile string            `json:"token_file,omitempty" jsonschema:"a file holding a new token"`
		DryRun    bool              `json:"dry_run,omitempty"    jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "metric_server_update",
		Description: "Change a metric server's settings by PVE's names, pause it, or give it a new token from a file. Each change is said with what it was; what is already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in metricServerUpdateIn) (*mcp.CallToolResult, metricServerOut, error) {
		out := metricServerOut{Changes: []string{}, DryRun: in.DryRun}
		given, err := merged(in.Settings, nil)
		if err != nil {
			return nil, out, err
		}
		if _, err := metricServer(ctx, r, in.ID); err != nil {
			return nil, out, err
		}
		path := "/cluster/metrics/server/" + url.PathEscape(in.ID)
		have, err := entryAt(ctx, r, path)
		if err != nil {
			return nil, out, fmt.Errorf("reading the metric server %s: %w", in.ID, err)
		}

		send, err := out.changesTo(have, given, in.Remove)
		if err != nil {
			return nil, out, err
		}
		if err := out.fromFile(send, "token", in.TokenFile); err != nil {
			return nil, out, err
		}
		switch {
		case len(given)+len(in.Remove) == 0 && in.TokenFile == "":
			return nil, out, errors.New("give settings to set, remove to take away, or token_file")
		case len(out.Changes) == 0:
			out.noted("nothing needed doing: the metric server %s is already as asked", in.ID)

			return nil, out, nil
		case in.DryRun:
			return nil, out, nil
		}

		// PVE takes a change only with the server and port in it, changed or not
		send["server"], send["port"] = cmp.Or(send["server"], have["server"]), cmp.Or(send["port"], have["port"])
		withDigest(send, have)
		if err := settingsCall(ctx, r.pve, http.MethodPut, path, send, nil); err != nil {
			return nil, out, fmt.Errorf("changing the metric server %s: %w", in.ID, err)
		}
		out.Server, err = metricServer(ctx, r, in.ID)

		return nil, out, err
	})

	type metricServerDeleteIn struct {
		ID      string `json:"id"                jsonschema:"its id, as metric_server_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type metricServerDeleteOut struct {
		removal
		ID string `json:"id"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "metric_server_delete",
		Description: "Stop sending the cluster's numbers to a metric server and forget it; what it holds already stays there. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in metricServerDeleteIn) (*mcp.CallToolResult, metricServerDeleteOut, error) {
		out := metricServerDeleteOut{ID: in.ID}
		have, err := metricServer(ctx, r, in.ID)
		if err != nil {
			return nil, out, err
		}

		out.goes("the %s server %s:%d the cluster sends its numbers to", have.Type, have.Server, have.Port)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, "/cluster/metrics/server/"+url.PathEscape(in.ID), nil); err != nil {
			return nil, out, fmt.Errorf("removing the metric server %s: %w", in.ID, err)
		}
		out.done()

		return nil, out, nil
	})
}

// notifyTypes are the kinds of notification target, each with the settings among it that are lists and the one that holds its secret.
var notifyTypes = map[string]struct {
	lists  []string
	secret string
}{
	"sendmail": {lists: []string{"mailto", "mailto-user"}},
	"smtp":     {lists: []string{"mailto", "mailto-user"}, secret: "password"},
	"gotify":   {secret: "token"},
	"webhook":  {lists: []string{"header", "secret"}},
}

// notifyTarget is somewhere the cluster's notifications go: an email sent by the node or a mail server, a Gotify server, or a webhook.
type notifyTarget struct {
	Name     string            `json:"name"`
	Type     string            `json:"type"               jsonschema:"sendmail for mail sent by the node, smtp for mail sent through a mail server, gotify, or webhook"`
	Enabled  bool              `json:"enabled"`
	BuiltIn  bool              `json:"built_in,omitempty" jsonschema:"one PVE comes with, which can be changed but not removed"`
	Comment  string            `json:"comment,omitempty"`
	Settings map[string]string `json:"settings,omitempty" jsonschema:"its other settings by PVE's names, a list's items between semicolons; a password, token or secret's value is never shown"`
}

// notifyTargets are the notification targets by name, each with its settings.
func notifyTargets(ctx context.Context, r *registry) ([]notifyTarget, error) {
	all, err := entries(ctx, r, "/cluster/notifications/targets", "name")
	if err != nil {
		return nil, fmt.Errorf("listing the notification targets: %w", err)
	}
	rows := make([]notifyTarget, 0, len(all))
	for _, name := range slices.Sorted(maps.Keys(all)) {
		t := all[name]
		s, err := entryAt(ctx, r, "/cluster/notifications/endpoints/"+url.PathEscape(t["type"])+"/"+url.PathEscape(name))
		if err != nil {
			return nil, fmt.Errorf("reading the notification target %s: %w", name, err)
		}
		row := notifyTarget{Name: name, Type: t["type"], Enabled: t["disable"] != "1", BuiltIn: strings.Contains(t["origin"], "builtin"), Comment: t["comment"], Settings: s}
		for _, k := range []string{"name", "comment", "disable", "digest", "origin", "password", "token"} {
			delete(row.Settings, k)
		}
		rows = append(rows, row)
	}

	return rows, nil
}

// notifyTargetNamed is one notification target, or an error naming where they are listed when there is none of that name.
func notifyTargetNamed(ctx context.Context, r *registry, name string) (*notifyTarget, error) {
	all, err := notifyTargets(ctx, r)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(all, func(t notifyTarget) bool { return t.Name == name }); i >= 0 {
		return &all[i], nil
	}

	return nil, missing{fmt.Errorf("there is no notification target %q: notification_target_list lists them", name)}
}

// webhookSecrets are a webhook's secrets from the files given, by name, as PVE takes them, with each change said.
func (c *changed) webhookSecrets(files map[string]string) ([]string, error) {
	out := []string{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		secret, note, err := passwordFrom(files[name])
		if err != nil {
			return nil, err
		}
		c.noted("%s", note)
		c.did("would set its secret %s to the one in %s", "set its secret %s to the one in %s", name, files[name])
		out = append(out, "name="+name+",value="+base64.StdEncoding.EncodeToString([]byte(secret)))
	}

	return out, nil
}

// notifyOut is what a tool that makes or changes a notification target answers.
type notifyOut struct {
	changed
	Target *notifyTarget `json:"target,omitempty" jsonschema:"the target once made or changed; none on a dry run"`
}

func registerNotifyTools(r *registry) {
	type notifyTargetListOut struct {
		Targets []notifyTarget `json:"targets" jsonschema:"by name"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "notification_target_list",
		Description: "List where the cluster's notifications can go, of backups, replication, fencing and updates: mail sent by the node or through a mail server, a Gotify server, or a webhook, with their settings. Which go where is notification_matcher_list's.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpregistry.PageIn) (*mcp.CallToolResult, notifyTargetListOut, error) {
		rows, err := notifyTargets(ctx, r)
		var out notifyTargetListOut
		out.Targets, out.PageOut = mcpregistry.Page(rows, in)

		return nil, out, err
	})

	type notifyTargetCreateIn struct {
		Name        string            `json:"name"                   jsonschema:"its name, which a matcher's targets take"`
		Type        string            `json:"type"                   jsonschema:"sendmail, smtp, gotify or webhook"`
		Settings    map[string]string `json:"settings"               jsonschema:"its settings by PVE's names, a list's items between semicolons: for sendmail mailto; for smtp server, from-address and mailto; for gotify server; for webhook url and method"`
		SecretFile  string            `json:"secret_file,omitempty"  jsonschema:"for smtp, a file on this machine holding the mail server's password; for gotify, its token; kept out of the chat"`
		SecretFiles map[string]string `json:"secret_files,omitempty" jsonschema:"for webhook, its secrets by name, each a file holding its value: {\"token\": \"/path/to/file\"}"`
		DryRun      bool              `json:"dry_run,omitempty"      jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "notification_target_create",
		Description: "Add somewhere the cluster's notifications can go: mail sent by the node or through a mail server, a Gotify server, or a webhook. A password, token or secret is read from a file and never answered. notification_matcher_create says which go there.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in notifyTargetCreateIn) (*mcp.CallToolResult, notifyOut, error) {
		out := notifyOut{Changes: []string{}, DryRun: in.DryRun}
		kind, ok := notifyTypes[in.Type]
		if !ok {
			return nil, out, fmt.Errorf("type %q is not sendmail, smtp, gotify or webhook", in.Type)
		}
		switch have, err := notifyTargetNamed(ctx, r, in.Name); {
		case err == nil:
			out.Target = have
			out.noted("nothing needed doing: there is a notification target %s already; notification_target_update changes it", in.Name)

			return nil, out, nil
		case !isMissing(err):
			return nil, out, err
		}
		send, err := merged(in.Settings, map[string]string{"name": in.Name})
		if err != nil {
			return nil, out, err
		}

		out.did("would add the %s notification target %s", "added the %s notification target %s", in.Type, in.Name)
		if err := out.fromFile(send, kind.secret, in.SecretFile); err != nil {
			return nil, out, err
		}
		secrets, err := out.webhookSecrets(in.SecretFiles)
		if err != nil || in.DryRun {
			return nil, out, err
		}
		body := sdnBody(send, kind.lists...)
		if len(secrets) > 0 {
			body["secret"] = secrets
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/notifications/endpoints/"+in.Type, body, nil); err != nil {
			return nil, out, fmt.Errorf("adding the notification target %s: %w", in.Name, err)
		}
		out.Target, err = notifyTargetNamed(ctx, r, in.Name)

		return nil, out, err
	})

	type notifyTargetUpdateIn struct {
		Name        string            `json:"name"                   jsonschema:"its name, as notification_target_list gives it"`
		Settings    map[string]string `json:"settings,omitempty"     jsonschema:"settings to set by PVE's names, a list's items between semicolons, as disable 1 to pause it"`
		Remove      []string          `json:"remove,omitempty"       jsonschema:"settings to take away"`
		SecretFile  string            `json:"secret_file,omitempty"  jsonschema:"for smtp a file holding a new password, for gotify a new token"`
		SecretFiles map[string]string `json:"secret_files,omitempty" jsonschema:"for webhook, secrets to set by name, each a file holding its value; its other secrets are kept"`
		DryRun      bool              `json:"dry_run,omitempty"      jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "notification_target_update",
		Description: "Change a notification target's settings by PVE's names, pause it, or give it a new password, token or secret from a file. Each change is said with what it was; what is already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in notifyTargetUpdateIn) (*mcp.CallToolResult, notifyOut, error) {
		out := notifyOut{Changes: []string{}, DryRun: in.DryRun}
		given, err := merged(in.Settings, nil)
		if err != nil {
			return nil, out, err
		}
		target, err := notifyTargetNamed(ctx, r, in.Name)
		if err != nil {
			return nil, out, err
		}
		kind := notifyTypes[target.Type]
		path := "/cluster/notifications/endpoints/" + url.PathEscape(target.Type) + "/" + url.PathEscape(in.Name)
		have, err := entryAt(ctx, r, path)
		if err != nil {
			return nil, out, fmt.Errorf("reading the notification target %s: %w", in.Name, err)
		}

		send, err := out.changesTo(have, given, in.Remove)
		if err != nil {
			return nil, out, err
		}
		if err := out.fromFile(send, kind.secret, in.SecretFile); err != nil {
			return nil, out, err
		}
		secrets, err := out.webhookSecrets(in.SecretFiles)
		switch {
		case err != nil:
			return nil, out, err
		case len(given)+len(in.Remove)+len(in.SecretFiles) == 0 && in.SecretFile == "":
			return nil, out, errors.New("give settings to set, remove to take away, or a secret file")
		case len(out.Changes) == 0:
			out.noted("nothing needed doing: the notification target %s is already as asked", in.Name)
			out.Target = target

			return nil, out, nil
		case in.DryRun:
			return nil, out, nil
		}

		withDigest(send, have)
		body := sdnBody(send, kind.lists...)
		if len(secrets) > 0 {
			for item := range strings.SplitSeq(have["secret"], ";") {
				name := strings.TrimPrefix(strings.Split(item, ",")[0], "name=")
				if name != "" && in.SecretFiles[name] == "" {
					secrets = append(secrets, "name="+name)
				}
			}
			body["secret"] = secrets
		}
		if err := settingsCall(ctx, r.pve, http.MethodPut, path, body, nil); err != nil {
			return nil, out, fmt.Errorf("changing the notification target %s: %w", in.Name, err)
		}
		out.Target, err = notifyTargetNamed(ctx, r, in.Name)

		return nil, out, err
	})

	type notifyTargetDeleteIn struct {
		Name    string `json:"name"              jsonschema:"its name, as notification_target_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type notifyDeleteOut struct {
		removal
		Name string `json:"name"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "notification_target_delete",
		Description: "Remove a notification target made here; one PVE comes with is never removed. A matcher naming it sends nothing there from then on. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in notifyTargetDeleteIn) (*mcp.CallToolResult, notifyDeleteOut, error) {
		out := notifyDeleteOut{Name: in.Name}
		have, err := notifyTargetNamed(ctx, r, in.Name)
		switch {
		case err != nil:
			return nil, out, err
		case have.BuiltIn:
			return nil, out, fmt.Errorf("%s is a notification target PVE comes with, which is never removed: notification_target_update with disable 1 pauses it", in.Name)
		}
		matchers, err := notifyMatchers(ctx, r)
		if err != nil {
			return nil, out, err
		}

		out.goes("the %s notification target %s", have.Type, in.Name)
		for _, m := range matchers {
			if slices.Contains(m.Targets, in.Name) {
				out.goes("what the matcher %s sends there", m.Name)
			}
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, "/cluster/notifications/endpoints/"+url.PathEscape(have.Type)+"/"+url.PathEscape(in.Name), nil); err != nil {
			return nil, out, fmt.Errorf("removing the notification target %s: %w", in.Name, err)
		}
		out.done()

		return nil, out, nil
	})

	type notifyTargetTestIn struct {
		Name string `json:"name" jsonschema:"its name, as notification_target_list gives it"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "notification_target_test",
		Description: "Send a test notification to a target, to see that its settings work: mail is handed on, or the Gotify server or webhook answers. It is an error, in PVE's words, when sending fails.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in notifyTargetTestIn) (*mcp.CallToolResult, changed, error) {
		out := changed{Changes: []string{}}
		if _, err := notifyTargetNamed(ctx, r, in.Name); err != nil {
			return nil, out, err
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/notifications/targets/"+url.PathEscape(in.Name)+"/test", map[string]string{}, nil); err != nil {
			return nil, out, fmt.Errorf("sending a test notification to %s: %w", in.Name, err)
		}
		out.did("", "sent a test notification to %s", in.Name)

		return nil, out, nil
	})

	registerNotifyMatchers(r)
}

// notifyMatcher says which notifications go to which targets.
type notifyMatcher struct {
	Name       string   `json:"name"`
	Targets    []string `json:"targets"              jsonschema:"where what it matches goes"`
	Severities []string `json:"severities,omitempty" jsonschema:"only notifications of these severities: info, notice, warning, error, unknown"`
	Fields     []string `json:"fields,omitempty"     jsonschema:"only notifications whose fields match: exact:type=vzdump, regex:hostname=^pve"`
	Calendar   []string `json:"calendar,omitempty"   jsonschema:"only notifications sent at these times, as mon..fri 8-18"`
	Mode       string   `json:"mode,omitempty"       jsonschema:"all when every condition must match, the default; any when one is enough"`
	Invert     bool     `json:"invert,omitempty"     jsonschema:"what does not match is sent instead"`
	Enabled    bool     `json:"enabled"`
	BuiltIn    bool     `json:"built_in,omitempty"   jsonschema:"one PVE comes with, which can be changed but not removed"`
	Comment    string   `json:"comment,omitempty"`
}

// semicolons are a list PVE answered, as settingsOf writes it: its items between semicolons.
func semicolons(s string) []string {
	out := []string{}
	for item := range strings.SplitSeq(s, ";") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}

	return out
}

// notifyMatchers are the notification matchers by name.
func notifyMatchers(ctx context.Context, r *registry) ([]notifyMatcher, error) {
	all, err := entries(ctx, r, "/cluster/notifications/matchers", "name")
	if err != nil {
		return nil, fmt.Errorf("listing the notification matchers: %w", err)
	}
	rows := make([]notifyMatcher, 0, len(all))
	for _, name := range slices.Sorted(maps.Keys(all)) {
		m := all[name]
		rows = append(rows, notifyMatcher{Name: name, Targets: semicolons(m["target"]), Severities: semicolons(m["match-severity"]), Fields: semicolons(m["match-field"]), Calendar: semicolons(m["match-calendar"]), Mode: m["mode"], Invert: m["invert-match"] == "1", Enabled: m["disable"] != "1", BuiltIn: strings.Contains(m["origin"], "builtin"), Comment: m["comment"]})
	}

	return rows, nil
}

// notifyMatcherNamed is one matcher, or an error naming where they are listed when there is none of that name.
func notifyMatcherNamed(ctx context.Context, r *registry, name string) (*notifyMatcher, error) {
	all, err := notifyMatchers(ctx, r)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(all, func(m notifyMatcher) bool { return m.Name == name }); i >= 0 {
		return &all[i], nil
	}

	return nil, missing{fmt.Errorf("there is no notification matcher %q: notification_matcher_list lists them", name)}
}

// matcherLists are a matcher's settings that are lists.
var matcherLists = []string{"target", "match-severity", "match-field", "match-calendar"}

func registerNotifyMatchers(r *registry) {
	type notifyMatcherListOut struct {
		Matchers []notifyMatcher `json:"matchers" jsonschema:"by name"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "notification_matcher_list",
		Description: "List what says which of the cluster's notifications go where: each matcher's targets, and the severities, fields and times it matches.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpregistry.PageIn) (*mcp.CallToolResult, notifyMatcherListOut, error) {
		rows, err := notifyMatchers(ctx, r)
		var out notifyMatcherListOut
		out.Matchers, out.PageOut = mcpregistry.Page(rows, in)

		return nil, out, err
	})

	type notifyMatcherOut struct {
		changed
		Matcher *notifyMatcher `json:"matcher,omitempty" jsonschema:"the matcher once made or changed; none on a dry run"`
	}
	type notifyMatcherCreateIn struct {
		Name       string   `json:"name"`
		Targets    []string `json:"targets"              jsonschema:"where what it matches goes, as notification_target_list gives them"`
		Severities []string `json:"severities,omitempty" jsonschema:"only notifications of these severities: info, notice, warning, error, unknown"`
		Fields     []string `json:"fields,omitempty"     jsonschema:"only notifications whose fields match: exact:type=vzdump for backups, regex:hostname=^pve"`
		Calendar   []string `json:"calendar,omitempty"   jsonschema:"only notifications sent at these times, as mon..fri 8-18"`
		Mode       string   `json:"mode,omitempty"       jsonschema:"all when every condition must match, the default; any when one is enough"`
		Invert     bool     `json:"invert,omitempty"     jsonschema:"send what does not match instead"`
		Comment    string   `json:"comment,omitempty"`
		DryRun     bool     `json:"dry_run,omitempty"    jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "notification_matcher_create",
		Description: "Say which of the cluster's notifications go to which targets: by severity, by their fields, as backups alone, and by the time they are sent. A matcher of that name already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in notifyMatcherCreateIn) (*mcp.CallToolResult, notifyMatcherOut, error) {
		out := notifyMatcherOut{Changes: []string{}, DryRun: in.DryRun}
		switch have, err := notifyMatcherNamed(ctx, r, in.Name); {
		case err == nil:
			out.Matcher = have
			out.noted("nothing needed doing: there is a notification matcher %s already; notification_matcher_update changes it", in.Name)

			return nil, out, nil
		case !isMissing(err):
			return nil, out, err
		}
		if len(in.Targets) == 0 {
			return nil, out, errors.New("give targets: where what it matches goes")
		}
		for _, t := range in.Targets {
			if _, err := notifyTargetNamed(ctx, r, t); err != nil {
				return nil, out, err
			}
		}

		send := map[string]string{"name": in.Name, "target": strings.Join(in.Targets, ";"), "match-severity": strings.Join(in.Severities, ";"), "match-field": strings.Join(in.Fields, ";"), "match-calendar": strings.Join(in.Calendar, ";"), "mode": in.Mode, "comment": in.Comment}
		if in.Invert {
			send["invert-match"] = "1"
		}
		maps.DeleteFunc(send, func(_, v string) bool { return v == "" })
		matches := map[bool]string{true: "does not match", false: "matches"}[in.Invert]
		out.did("would send what %s %s to %s", "sent what %s %s to %s", in.Name, matches, strings.Join(in.Targets, ", "))
		if in.DryRun {
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/notifications/matchers", sdnBody(send, matcherLists...), nil); err != nil {
			return nil, out, fmt.Errorf("adding the notification matcher %s: %w", in.Name, err)
		}
		var err error
		out.Matcher, err = notifyMatcherNamed(ctx, r, in.Name)

		return nil, out, err
	})

	type notifyMatcherUpdateIn struct {
		Name     string            `json:"name"               jsonschema:"its name, as notification_matcher_list gives it"`
		Settings map[string]string `json:"settings,omitempty" jsonschema:"settings to set by PVE's names, a list's items between semicolons: target, match-severity, match-field, match-calendar, mode, invert-match, disable, comment"`
		Remove   []string          `json:"remove,omitempty"   jsonschema:"settings to take away, as match-calendar to match at any time"`
		DryRun   bool              `json:"dry_run,omitempty"  jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "notification_matcher_update",
		Description: "Change which notifications a matcher sends where, by PVE's names for its settings, or pause it. Each change is said with what it was; what is already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in notifyMatcherUpdateIn) (*mcp.CallToolResult, notifyMatcherOut, error) {
		out := notifyMatcherOut{Changes: []string{}, DryRun: in.DryRun}
		given, err := merged(in.Settings, nil)
		if err != nil {
			return nil, out, err
		}
		if _, err := notifyMatcherNamed(ctx, r, in.Name); err != nil {
			return nil, out, err
		}
		path := "/cluster/notifications/matchers/" + url.PathEscape(in.Name)
		have, err := entryAt(ctx, r, path)
		if err != nil {
			return nil, out, fmt.Errorf("reading the notification matcher %s: %w", in.Name, err)
		}

		if _, err := out.changeEntry(ctx, r, "notification matcher "+in.Name, path, have, given, in.Remove, matcherLists...); err != nil || in.DryRun {
			return nil, out, err
		}
		out.Matcher, err = notifyMatcherNamed(ctx, r, in.Name)

		return nil, out, err
	})

	type notifyMatcherDeleteIn struct {
		Name    string `json:"name"              jsonschema:"its name, as notification_matcher_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type notifyDeleteOut struct {
		removal
		Name string `json:"name"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "notification_matcher_delete",
		Description: "Remove a notification matcher made here; what it matched goes nowhere through it from then on. One PVE comes with is never removed. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in notifyMatcherDeleteIn) (*mcp.CallToolResult, notifyDeleteOut, error) {
		out := notifyDeleteOut{Name: in.Name}
		have, err := notifyMatcherNamed(ctx, r, in.Name)
		switch {
		case err != nil:
			return nil, out, err
		case have.BuiltIn:
			return nil, out, fmt.Errorf("%s is a matcher PVE comes with, which is never removed: notification_matcher_update with disable 1 pauses it", in.Name)
		}

		out.goes("the notification matcher %s, sending what it matches to %s", in.Name, strings.Join(have.Targets, ", "))
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, "/cluster/notifications/matchers/"+url.PathEscape(in.Name), nil); err != nil {
			return nil, out, fmt.Errorf("removing the notification matcher %s: %w", in.Name, err)
		}
		out.done()

		return nil, out, nil
	})
}

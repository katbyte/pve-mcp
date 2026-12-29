package tools

import (
	"cmp"
	"context"
	"encoding/json"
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

// The cluster's log, when a schedule runs, what a user may do and where, and the jobs that bring a realm's users in on a schedule.

// realmJobRow is a job that brings a realm's users and groups in from its server on a schedule.
type realmJobRow struct {
	ID             string   `json:"id"`
	Realm          string   `json:"realm"`
	Schedule       string   `json:"schedule"                  jsonschema:"when it runs, as PVE writes it: daily, sun 02:00, */6:00"`
	Scope          string   `json:"scope,omitempty"           jsonschema:"what it brings in: users, groups or both"`
	RemoveVanished []string `json:"remove_vanished,omitempty" jsonschema:"for users and groups gone from the server, what goes here too"`
	EnableNew      bool     `json:"enable_new"                jsonschema:"whether users brought in may sign in at once"`
	Enabled        bool     `json:"enabled"`
	Comment        string   `json:"comment,omitempty"`
	LastRun        string   `json:"last_run,omitempty"`
	NextRun        string   `json:"next_run,omitempty"`
}

func realmJobOf(s map[string]string) realmJobRow {
	last, _ := strconv.ParseInt(s["last-run"], 10, 64)
	next, _ := strconv.ParseInt(s["next-run"], 10, 64)
	row := realmJobRow{ID: s["id"], Realm: s["realm"], Schedule: s["schedule"], Scope: s["scope"], EnableNew: s["enable-new"] != "0", Enabled: s["enabled"] != "0", Comment: s["comment"], LastRun: when(last), NextRun: when(next)}
	for v := range strings.SplitSeq(s["remove-vanished"], ";") {
		if v != "" && v != "none" {
			row.RemoveVanished = append(row.RemoveVanished, v)
		}
	}

	return row
}

func realmJobs(ctx context.Context, r *registry) (map[string]map[string]string, error) {
	all, err := entries(ctx, r, "/cluster/jobs/realm-sync", "id")
	if err != nil {
		return nil, fmt.Errorf("listing the realm sync jobs: %w", err)
	}

	return all, nil
}

func registerClusterJobTools(r *registry) {
	type logRow struct {
		When     string `json:"when"`
		Node     string `json:"node"`
		User     string `json:"user,omitempty"`
		Service  string `json:"service,omitempty" jsonschema:"what wrote it: pvedaemon, pvescheduler, pve-ha-crm and the like"`
		Priority int    `json:"priority"          jsonschema:"how serious, as syslog counts: 3 an error, 4 a warning, 6 for information"`
		Message  string `json:"message"`
	}
	type clusterLogIn struct {
		Most int `json:"most,omitempty" jsonschema:"how many of the newest entries, at most 1000; 50 unless given"`
	}
	type clusterLogOut struct {
		Entries []logRow `json:"entries" jsonschema:"newest first"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "cluster_log",
		Description: "Read the cluster's log, newest first: tasks started and ended, who signed in, and what each node's services said, across every node.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in clusterLogIn) (*mcp.CallToolResult, clusterLogOut, error) {
		out := clusterLogOut{Entries: []logRow{}}
		var raw []map[string]json.RawMessage
		if err := readCall(ctx, r.pve, "/cluster/log?max="+strconv.Itoa(min(cmp.Or(in.Most, 50), 1000)), &raw); err != nil {
			return nil, out, fmt.Errorf("reading the cluster's log: %w", err)
		}
		type stamped struct {
			at  int64
			row logRow
		}
		rows := []stamped{}
		for _, e := range raw {
			s := settingsOf(e)
			at, _ := strconv.ParseInt(s["time"], 10, 64)
			pri, _ := strconv.Atoi(s["pri"])
			rows = append(rows, stamped{at, logRow{When: when(at), Node: s["node"], User: s["user"], Service: s["tag"], Priority: pri, Message: s["msg"]}})
		}
		slices.SortStableFunc(rows, func(a, b stamped) int { return cmp.Compare(b.at, a.at) })
		for _, s := range rows {
			out.Entries = append(out.Entries, s.row)
		}

		return nil, out, nil
	})

	type scheduleCheckIn struct {
		Schedule string `json:"schedule"        jsonschema:"a schedule as PVE writes one for its jobs: daily, sat 03:00, mon..fri 21:30, */15"`
		Times    int    `json:"times,omitempty" jsonschema:"how many of its next runs to give, at most 100; 10 unless given"`
	}
	type scheduleCheckOut struct {
		Schedule string   `json:"schedule"`
		Next     []string `json:"next"     jsonschema:"when it next runs, soonest first"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "schedule_check",
		Description: "Check a schedule for a backup, replication or other job before using it: PVE says when it would next run, or that it does not read it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in scheduleCheckIn) (*mcp.CallToolResult, scheduleCheckOut, error) {
		out := scheduleCheckOut{Schedule: in.Schedule, Next: []string{}}
		if strings.TrimSpace(in.Schedule) == "" {
			return nil, out, errors.New("schedule is required")
		}
		query := url.Values{"schedule": {in.Schedule}, "iterations": {strconv.Itoa(min(cmp.Or(in.Times, 10), 100))}}
		var runs []struct {
			Timestamp int64 `json:"timestamp"`
		}
		if err := readCall(ctx, r.pve, "/cluster/jobs/schedule-analyze?"+query.Encode(), &runs); err != nil {
			return nil, out, fmt.Errorf("checking the schedule %q: %w", in.Schedule, err)
		}
		for _, run := range runs {
			out.Next = append(out.Next, when(run.Timestamp))
		}

		return nil, out, nil
	})

	type grantRow struct {
		Path       string   `json:"path"       jsonschema:"where: / for everything, /vms/100, /storage/local, /pool/lab"`
		Privileges []string `json:"privileges" jsonschema:"what may be done there, by PVE's names"`
	}
	type userPermissionsIn struct {
		User string `json:"user,omitempty" jsonschema:"the user or token, user@realm or user@realm!name; the one this server signs in as unless given"`
		Path string `json:"path,omitempty" jsonschema:"only what may be done at this path, as /vms/100"`
	}
	type userPermissionsOut struct {
		User   string     `json:"user,omitempty"`
		Grants []grantRow `json:"grants"         jsonschema:"by path, what the roles given on it and above it, and the groups the user is in, add up to"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "user_permissions",
		Description: "Say what a user or token may do, and where, as PVE works it out from every role given to it and its groups on each path and above it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in userPermissionsIn) (*mcp.CallToolResult, userPermissionsOut, error) {
		out := userPermissionsOut{User: in.User, Grants: []grantRow{}}
		query := url.Values{}
		for k, v := range map[string]string{"userid": in.User, "path": in.Path} {
			if v != "" {
				query.Set(k, v)
			}
		}
		at := "/access/permissions"
		if len(query) > 0 {
			at += "?" + query.Encode()
		}
		var raw map[string]map[string]json.RawMessage
		if err := readCall(ctx, r.pve, at, &raw); err != nil {
			return nil, out, fmt.Errorf("asking what %s may do: %w", cmp.Or(in.User, "this server's user"), err)
		}
		for _, path := range slices.Sorted(maps.Keys(raw)) {
			privs := slices.Sorted(maps.Keys(raw[path]))
			out.Grants = append(out.Grants, grantRow{Path: path, Privileges: privs})
		}

		return nil, out, nil
	})

	type realmJobListIn struct {
		mcpregistry.PageIn
	}
	type realmJobListOut struct {
		Jobs []realmJobRow `json:"jobs" jsonschema:"by id"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "realm_sync_job_list",
		Description: "List the jobs that bring an LDAP or Active Directory realm's users and groups in from its server on a schedule, with when each last ran and runs next.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in realmJobListIn) (*mcp.CallToolResult, realmJobListOut, error) {
		var out realmJobListOut
		all, err := realmJobs(ctx, r)
		rows := make([]realmJobRow, 0, len(all))
		for _, id := range slices.Sorted(maps.Keys(all)) {
			rows = append(rows, realmJobOf(all[id]))
		}
		out.Jobs, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, err
	})

	type realmJobOut struct {
		changed
		Job *realmJobRow `json:"job,omitempty" jsonschema:"the job once made or changed; none on a dry run"`
	}
	type realmJobCreateIn struct {
		ID             string   `json:"id"                        jsonschema:"its name: letters, digits, - and _, starting with a letter"`
		Realm          string   `json:"realm"                     jsonschema:"an LDAP or Active Directory realm, as realm_list gives it"`
		Schedule       string   `json:"schedule"                  jsonschema:"when it runs, as PVE writes it: daily, sun 02:00"`
		Scope          string   `json:"scope,omitempty"           jsonschema:"what it brings in: users, groups, or both, the default"`
		RemoveVanished []string `json:"remove_vanished,omitempty" jsonschema:"for users and groups gone from the server, what goes here too: entry, acl, properties"`
		EnableNew      *bool    `json:"enable_new,omitempty"      jsonschema:"whether users brought in may sign in at once, the default"`
		Disabled       bool     `json:"disabled,omitempty"        jsonschema:"make it switched off"`
		Comment        string   `json:"comment,omitempty"`
		DryRun         bool     `json:"dry_run,omitempty"         jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "realm_sync_job_create",
		Description: "Make a job that brings an LDAP or Active Directory realm's users and groups in from its server on a schedule, as realm_sync does once. One of that id for that realm and schedule already is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in realmJobCreateIn) (*mcp.CallToolResult, realmJobOut, error) {
		out := realmJobOut{Changes: []string{}, DryRun: in.DryRun}
		if !ruleName.MatchString(in.ID) {
			return nil, out, fmt.Errorf("%q is not a name PVE takes for a job: letters, digits, - and _, starting with a letter", in.ID)
		}
		realm, err := realmNamed(ctx, r, in.Realm)
		switch {
		case err != nil:
			return nil, out, err
		case realm.Type != "ldap" && realm.Type != "ad":
			return nil, out, fmt.Errorf("%s is a %s realm, and only an LDAP or Active Directory one is brought in from its server", in.Realm, realm.Type)
		}
		all, err := realmJobs(ctx, r)
		if err != nil {
			return nil, out, err
		}
		if have := all[in.ID]; have != nil {
			if have["realm"] != in.Realm || have["schedule"] != in.Schedule {
				return nil, out, fmt.Errorf("there is a realm sync job %s already, for %s at %s: realm_sync_job_update changes it", in.ID, have["realm"], have["schedule"])
			}
			job := realmJobOf(have)
			out.Job = &job
			out.noted("nothing needed doing: the job %s is already there", in.ID)

			return nil, out, nil
		}

		send := map[string]string{"realm": in.Realm, "schedule": in.Schedule, "remove-vanished": cmp.Or(strings.Join(in.RemoveVanished, ";"), "none"), "enabled": flagText(!in.Disabled)}
		if in.Scope != "" {
			send["scope"] = in.Scope
		}
		if in.EnableNew != nil {
			send["enable-new"] = flagText(*in.EnableNew)
		}
		if in.Comment != "" {
			send["comment"] = in.Comment
		}
		out.did("would make the job %s, bringing %s in at %s", "made the job %s, bringing %s in at %s", in.ID, in.Realm, in.Schedule)
		if in.DryRun {
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/jobs/realm-sync/"+url.PathEscape(in.ID), send, nil); err != nil {
			return nil, out, fmt.Errorf("making the job %s: %w", in.ID, err)
		}
		if all, err = realmJobs(ctx, r); err == nil && all[in.ID] != nil {
			job := realmJobOf(all[in.ID])
			out.Job = &job
		}

		return nil, out, err
	})

	type realmJobUpdateIn struct {
		ID       string            `json:"id"`
		Settings map[string]string `json:"settings,omitempty" jsonschema:"the settings to set, by PVE's names: schedule, scope, remove-vanished (acl;entry), enable-new, enabled, comment"`
		Remove   []string          `json:"remove,omitempty"   jsonschema:"settings to take away, by name"`
		DryRun   bool              `json:"dry_run,omitempty"  jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "realm_sync_job_update",
		Description: "Change a realm sync job: when it runs, what it brings in, what goes for users gone from the server, or switch it off and on.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in realmJobUpdateIn) (*mcp.CallToolResult, realmJobOut, error) {
		out := realmJobOut{Changes: []string{}, DryRun: in.DryRun}
		all, err := realmJobs(ctx, r)
		if err != nil {
			return nil, out, err
		}
		have := all[in.ID]
		if have == nil {
			return nil, out, fmt.Errorf("there is no realm sync job %s: realm_sync_job_list lists them", in.ID)
		}
		if _, ok := in.Settings["realm"]; ok {
			return nil, out, errors.New("a job's realm does not change: make another job for the other realm")
		}
		job := realmJobOf(have)
		out.Job = &job

		send, err := out.changesTo(have, in.Settings, in.Remove)
		switch {
		case err != nil:
			return nil, out, err
		case len(send) == 0:
			out.noted("nothing needed doing: the job %s is already as asked", in.ID)

			return nil, out, nil
		case in.DryRun:
			return nil, out, nil
		}
		// PVE takes a change only with the schedule in it, changed or not
		send["schedule"] = cmp.Or(send["schedule"], have["schedule"])
		withDigest(send, have)
		if err := settingsCall(ctx, r.pve, http.MethodPut, "/cluster/jobs/realm-sync/"+url.PathEscape(in.ID), send, nil); err != nil {
			return nil, out, fmt.Errorf("changing the job %s: %w", in.ID, err)
		}
		if all, err = realmJobs(ctx, r); err == nil && all[in.ID] != nil {
			job := realmJobOf(all[in.ID])
			out.Job = &job
		}

		return nil, out, err
	})

	type realmJobDeleteIn struct {
		ID      string `json:"id"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "realm_sync_job_delete",
		Description: "Remove a realm sync job; the users and groups it brought in stay. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in realmJobDeleteIn) (*mcp.CallToolResult, removal, error) {
		var out removal
		all, err := realmJobs(ctx, r)
		switch {
		case err != nil:
			return nil, out, err
		case all[in.ID] == nil:
			return nil, out, fmt.Errorf("there is no realm sync job %s: realm_sync_job_list lists them", in.ID)
		}
		out.goes("the job %s, which brings %s in at %s", in.ID, all[in.ID]["realm"], all[in.ID]["schedule"])
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, "/cluster/jobs/realm-sync/"+url.PathEscape(in.ID), nil); err != nil {
			return nil, out, fmt.Errorf("removing the job %s: %w", in.ID, err)
		}
		out.done()

		return nil, out, nil
	})
}

package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskRow is a task as every tool says of one, spelled as pbs-mcp spells its own, so a question about a backup can follow it across both servers.
type taskRow struct {
	UPID     string `json:"upid"                jsonschema:"the task's id, which task_get and task_log take"`
	Node     string `json:"node"                jsonschema:"the node it runs on"`
	Type     string `json:"type"                jsonschema:"what kind of task it is: vzdump for a backup, qmstart and vzstart for starting a guest, qmsnapshot, imgcopy and the like"`
	WorkerID string `json:"worker_id,omitempty" jsonschema:"what it is about, most often a guest's id"`
	User     string `json:"user"                jsonschema:"who started it: a user, or an API token as user@realm!name"`
	Status   string `json:"status"              jsonschema:"running while it runs; then OK, WARNINGS: n, or what went wrong in PVE's words"`
	OK       bool   `json:"ok"                  jsonschema:"whether it ended and did what it was for: OK, or with warnings only"`
	Started  string `json:"started"             jsonschema:"when it started"`
	Ended    string `json:"ended,omitempty"     jsonschema:"when it ended; none while it runs"`
	Seconds  int64  `json:"duration_seconds"    jsonschema:"how long it ran, or has been running"`
	Warnings bool   `json:"warnings,omitempty"  jsonschema:"whether it ended with warnings, which task_log shows"`
}

// taskRowOf is a task from its id and how it ended: an empty status for one still running.
func taskRowOf(upid, status string, ended int64, now time.Time) taskRow {
	row := taskRow{UPID: upid, Status: cmp.Or(status, "running")}
	if u, err := pve.ParseUPID(upid); err == nil {
		row.Node, row.Type, row.WorkerID, row.User, row.Started = u.Node, u.Type, u.ID, u.User, u.Started.Format(time.RFC3339)
		end := now
		if ended > 0 {
			end = time.Unix(ended, 0)
		}
		row.Seconds = int64(end.Sub(u.Started).Seconds())
	}
	if status != "" {
		row.Ended = when(ended)
		row.Warnings = strings.HasPrefix(status, "WARNINGS")
		row.OK = status == "OK" || row.Warnings
	}

	return row
}

// onlineNodes are the names of the nodes that answer, sorted: a node that is down cannot be asked for its tasks, its guests or its storage.
func onlineNodes(ctx context.Context, r *registry) ([]string, error) {
	res, err := r.pve.GetNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the nodes: %w", err)
	}

	out := []string{}
	for _, n := range res.Answer {
		if n.Status == "online" {
			out = append(out, n.Node)
		}
	}
	slices.Sort(out)

	return out, nil
}

// taskQuery is what a list of tasks is narrowed to.
type taskQuery struct {
	Node   string
	Type   string
	VMID   int64
	Errors bool
	Since  time.Time
	Until  time.Time
}

// tasksOf lists the tasks of the nodes that answer, or of one, newest first, and the nodes PVE could not reach just then, whose tasks are left out.
// Each node keeps its own list, and is asked for every task in the window.
func tasksOf(ctx context.Context, r *registry, q taskQuery) ([]taskRow, []string, error) {
	nodes := []string{q.Node}
	if q.Node == "" {
		var err error
		if nodes, err = onlineNodes(ctx, r); err != nil {
			return nil, nil, err
		}
	}

	// a node keeps its tasks for a long time, and its list is read in one go: the window is what keeps it short
	sinceSeconds, untilSeconds := q.Since.Unix(), q.Until.Unix()
	opts := pve.GetNodesByNodeTasksOptions{Source: "all", Limit: new(int64(100000)), Since: &sinceSeconds, Typefilter: q.Type}
	if q.Errors {
		opts.Errors = new(true)
	}
	if !q.Until.IsZero() {
		opts.Until = &untilSeconds
	}
	if q.VMID > 0 {
		opts.Vmid = &q.VMID
	}

	now := time.Now()
	rows, missed := []taskRow{}, []string{}
	for _, node := range nodes {
		res, err := r.pve.GetNodesByNodeTasks(ctx, node, opts)
		switch {
		// one node of many PVE could not reach, as while its API restarts, is left out; one asked for by name is not
		case err != nil && q.Node == "" && unreached(err):
			missed = append(missed, node)

			continue
		case err != nil:
			return nil, nil, fmt.Errorf("listing the tasks of node %s: %w", node, err)
		}
		for _, t := range res.Answer {
			rows = append(rows, taskRowOf(t.Upid, t.Status, t.Endtime, now))
		}
	}
	slices.SortStableFunc(rows, func(a, b taskRow) int {
		return cmp.Or(strings.Compare(b.Started, a.Started), strings.Compare(a.UPID, b.UPID))
	})

	return rows, missed, nil
}

// sinceOf is the start of a window given as RFC 3339 or as a number of hours back, or def hours back when none is given.
func sinceOf(given string, hours int, def time.Duration) (time.Time, error) {
	switch {
	case given != "" && hours > 0:
		return time.Time{}, errors.New("give since or hours, not both")
	case given != "":
		t, err := time.Parse(time.RFC3339, given)
		if err != nil {
			return time.Time{}, fmt.Errorf("since %q is not a time in RFC 3339, e.g. 2026-12-01T00:00:00Z", given)
		}

		return t, nil
	case hours > 0:
		return time.Now().Add(-time.Duration(hours) * time.Hour), nil
	default:
		return time.Now().Add(-def), nil
	}
}

func registerTaskTools(r *registry) {
	type taskListIn struct {
		Node    string `json:"node,omitempty"    jsonschema:"only this node's tasks; every node that answers when not given"`
		Type    string `json:"type,omitempty"    jsonschema:"only tasks of this kind, e.g. vzdump for backups"`
		VMID    int64  `json:"vmid,omitempty"    jsonschema:"only tasks about this guest"`
		Failed  bool   `json:"failed,omitempty"  jsonschema:"only tasks that did not end OK"`
		Running bool   `json:"running,omitempty" jsonschema:"only tasks still running"`
		Since   string `json:"since,omitempty"   jsonschema:"only tasks started since this time, in RFC 3339"`
		Hours   int    `json:"hours,omitempty"   jsonschema:"only tasks started in the last this many hours; the last 7 days when neither this nor since is given"`
		mcpregistry.PageIn
	}
	type taskListOut struct {
		Tasks []taskRow `json:"tasks"`
		Note  string    `json:"note,omitempty" jsonschema:"what could not be read: a node PVE could not reach just then"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "task_list",
		Description: "List what the cluster's nodes have done and are doing, newest first: backups, starts, migrations, snapshots, each with who started it, when, how long it took and how it ended. The last 7 days unless told otherwise; filter by node, kind, guest, failed or running. task_log shows what one said.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in taskListIn) (*mcp.CallToolResult, taskListOut, error) {
		since, err := sinceOf(in.Since, in.Hours, 7*24*time.Hour)
		if err != nil {
			return nil, taskListOut{}, err
		}

		rows, missed, err := tasksOf(ctx, r, taskQuery{Node: in.Node, Type: in.Type, VMID: in.VMID, Errors: in.Failed, Since: since})
		if err != nil {
			return nil, taskListOut{}, err
		}
		if in.Running {
			rows = slices.DeleteFunc(rows, func(t taskRow) bool { return t.Ended != "" })
		}
		if in.Failed {
			rows = slices.DeleteFunc(rows, func(t taskRow) bool { return t.OK || t.Ended == "" })
		}

		out := taskListOut{}
		out.Tasks, out.PageOut = mcpregistry.Page(rows, in.PageIn)
		if len(missed) > 0 {
			out.Note = fmt.Sprintf("PVE could not reach %s just then, so its tasks are left out", strings.Join(missed, " or "))
		}

		return nil, out, nil
	})

	type taskIn struct {
		UPID string `json:"upid" jsonschema:"the task's id, as a list of tasks or the tool that started it gives it: UPID:node:..."`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "task_get",
		Description: "Say how one task is doing: running, or how it ended, with when it started and ended and who started it. task_log shows what it said.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in taskIn) (*mcp.CallToolResult, taskRow, error) {
		row, err := taskNow(ctx, r, in.UPID)

		return nil, row, err
	})

	type taskLogIn struct {
		UPID string `json:"upid"           jsonschema:"the task's id"`
		Tail int    `json:"tail,omitempty" jsonschema:"only the last this many lines, where a failure is said; offset and limit are then not used"`
		mcpregistry.PageIn
	}
	type taskLogOut struct {
		Lines []string `json:"lines" jsonschema:"what the task wrote, a line each, in order"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "task_log",
		Description: "Show what a task wrote as it ran, line by line: what a backup copied and how fast, and why a task failed, which is in its last lines (tail).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in taskLogIn) (*mcp.CallToolResult, taskLogOut, error) {
		u, err := pve.ParseUPID(strings.TrimSpace(in.UPID))
		if err != nil {
			return nil, taskLogOut{}, err
		}

		// a backup's log can run to many thousands of lines, so it is read a line at a time and only the lines asked for are kept
		limit, offset := in.Args()
		lines, total := []string{}, 0
		keep := func(l pve.GetNodesByNodeTasksByUpidLogAnswer) error {
			switch {
			case in.Tail > 0:
				if len(lines) == 2*in.Tail {
					lines = append(lines[:0], lines[in.Tail:]...)
				}
				lines = append(lines, l.T)
			case total >= offset && total < offset+limit:
				lines = append(lines, l.T)
			}
			total++

			return nil
		}

		var start, all int64 = 0, 1000000
		if _, err := r.pve.GetNodesByNodeTasksByUpidLog(client.EachItem(ctx, keep), u.Node, u.String(), pve.GetNodesByNodeTasksByUpidLogOptions{Start: &start, Limit: &all}); err != nil {
			return nil, taskLogOut{}, fmt.Errorf("reading the log of %s: %w", u, err)
		}

		out := taskLogOut{}
		if in.Tail > 0 {
			lines = lines[max(0, len(lines)-in.Tail):]
			out.Lines, out.PageOut = lines, mcpregistry.Paged(total-len(lines), len(lines), total)

			return nil, out, nil
		}
		out.Lines, out.PageOut = lines, mcpregistry.Paged(offset, len(lines), total)

		return nil, out, nil
	})

	type taskStopIn struct {
		UPID   string `json:"upid"              jsonschema:"the task's id, as a list of tasks or the tool that started it gives it: UPID:node:..."`
		DryRun bool   `json:"dry_run,omitempty" jsonschema:"say what would be stopped and stop nothing"`
	}
	type taskStopOut struct {
		changed
		Task taskRow `json:"task" jsonschema:"the task, once it stopped or as it is"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "task_stop",
		Description: "Stop a task that is running: a backup or a migration that should not go on. What it did so far stays done, and a guest it locked may be left locked. A task that has ended is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in taskStopIn) (*mcp.CallToolResult, taskStopOut, error) {
		out := taskStopOut{Changes: []string{}, DryRun: in.DryRun}
		now, err := taskNow(ctx, r, in.UPID)
		out.Task = now
		if err != nil {
			return nil, out, err
		}
		if now.Ended != "" {
			out.noted("nothing needed doing: the task already ended, %s", now.Status)

			return nil, out, nil
		}
		what := strings.TrimSpace(now.Type + " " + now.WorkerID)
		if in.DryRun {
			out.did("would stop the task %s on %s, running since %s", "", what, now.Node, now.Started)

			return nil, out, nil
		}

		if _, err := r.pve.DeleteNodesByNodeTasksByUpid(ctx, now.Node, now.UPID); err != nil {
			return nil, out, fmt.Errorf("stopping %s: %w", now.UPID, err)
		}
		out.did("", "stopped the task %s on %s", what, now.Node)

		out.Task, err = waitForTask(ctx, r, now.UPID, 30*time.Second)

		return nil, out, err
	})
}

// taskNow is how a task is doing now.
func taskNow(ctx context.Context, r *registry, upid string) (taskRow, error) {
	return taskNowOn(ctx, r.pve, upid)
}

// taskNowOn is how a task is doing now, asked of a client of its own: root's, for a task only root may start.
func taskNowOn(ctx context.Context, c *pve.Client, upid string) (taskRow, error) {
	u, err := pve.ParseUPID(strings.TrimSpace(upid))
	if err != nil {
		return taskRow{}, err
	}

	res, err := c.GetNodesByNodeTasksByUpidStatus(ctx, u.Node, u.String())
	if err != nil {
		return taskRow{}, fmt.Errorf("reading task %s: %w", u, err)
	}

	status := ""
	if res.Status != "running" {
		status = cmp.Or(res.Exitstatus, "unknown")
	}
	endedSeconds := int64(0)
	if status != "" {
		// the state of one task says it ended and not when; the node's list says when
		endedSeconds = time.Now().Unix()
		if found, err := c.GetNodesByNodeTasks(ctx, u.Node, pve.GetNodesByNodeTasksOptions{Since: new(u.Started.Unix()), Until: new(u.Started.Unix()), Source: "archive"}); err == nil {
			for _, t := range found.Answer {
				if t.Upid == u.String() && t.Endtime > 0 {
					endedSeconds = t.Endtime
				}
			}
		}
	}

	return taskRowOf(u.String(), status, endedSeconds, time.Now()), nil
}

// waitForTask waits up to a while for a task to end, and says how it is doing when it has or the wait is over.
func waitForTask(ctx context.Context, r *registry, upid string, wait time.Duration) (taskRow, error) {
	return waitForTaskOn(ctx, r.pve, upid, wait)
}

// waitForTaskOn is waitForTask, asked of a client of its own.
func waitForTaskOn(ctx context.Context, c *pve.Client, upid string, wait time.Duration) (taskRow, error) {
	deadline := time.Now().Add(wait)
	for {
		row, err := taskNowOn(ctx, c, upid)
		if err != nil || row.Ended != "" || time.Now().After(deadline) {
			return row, err
		}

		select {
		case <-ctx.Done():
			return row, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

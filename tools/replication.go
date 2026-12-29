package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Replication: a guest's disks copied to another node on a schedule, so it can start there from the last copy when its own node fails.

// replicationRow is a job copying one guest's disks to another node.
type replicationRow struct {
	Job      string  `json:"job"                 jsonschema:"its id: the guest's id and a number, 100-0"`
	VMID     int64   `json:"vmid"`
	Name     string  `json:"name,omitempty"      jsonschema:"the guest's name"`
	Source   string  `json:"source,omitempty"    jsonschema:"the node it copies from, where the guest is"`
	Target   string  `json:"target"              jsonschema:"the node it copies to"`
	Schedule string  `json:"schedule"            jsonschema:"when it runs, as PVE writes a calendar event: */15 for every quarter hour, the default"`
	Rate     string  `json:"rate,omitempty"      jsonschema:"the most it copies a second, in megabytes; as fast as it can when none"`
	Enabled  bool    `json:"enabled"`
	Comment  string  `json:"comment,omitempty"`
	LastSync string  `json:"last_sync,omitempty" jsonschema:"when it last copied without failing"`
	NextSync string  `json:"next_sync,omitempty" jsonschema:"when it runs next"`
	Seconds  float64 `json:"seconds,omitempty"   jsonschema:"how long its last run took"`
	Failures int64   `json:"failures,omitempty"  jsonschema:"how many runs in a row failed"`
	Error    string  `json:"error,omitempty"     jsonschema:"why its last run failed, in PVE's words"`
	Running  bool    `json:"running,omitempty"`
	Removing bool    `json:"removing,omitempty"  jsonschema:"it is being removed, which its next run does"`
}

// replicationState is how a job last ran, as its source node says.
type replicationState struct {
	ID        string  `json:"id"`
	LastSync  int64   `json:"last_sync"`
	LastTry   int64   `json:"last_try"`
	NextSync  int64   `json:"next_sync"`
	Duration  float64 `json:"duration"`
	FailCount int64   `json:"fail_count"`
	Error     string  `json:"error"`
	PID       int64   `json:"pid"`
}

// replicationJobs are the cluster's replication jobs by id, each with how it last ran as its source node says.
func replicationJobs(ctx context.Context, r *registry) ([]replicationRow, error) {
	jobs, err := entries(ctx, r, "/cluster/replication", "id")
	if err != nil {
		return nil, fmt.Errorf("listing the replication jobs: %w", err)
	}
	if len(jobs) == 0 {
		return []replicationRow{}, nil
	}
	guests, err := clusterGuestRows(ctx, r)
	if err != nil {
		return nil, err
	}
	states := map[string]replicationState{}
	if nodes, err := onlineNodes(ctx, r); err == nil {
		for _, n := range nodes {
			var on []replicationState
			if readCall(ctx, r.pve, "/nodes/"+url.PathEscape(n)+"/replication", &on) == nil {
				for _, s := range on {
					states[s.ID] = s
				}
			}
		}
	}

	rows := make([]replicationRow, 0, len(jobs))
	for _, id := range slices.Sorted(maps.Keys(jobs)) {
		j := jobs[id]
		vmid, _ := strconv.ParseInt(j["guest"], 10, 64)
		row := replicationRow{Job: id, VMID: vmid, Target: j["target"], Schedule: cmp.Or(j["schedule"], "*/15"), Rate: j["rate"], Enabled: j["disable"] != "1", Comment: j["comment"], Removing: j["remove_job"] != ""}
		if g, ok := guests[vmid]; ok {
			row.Name, row.Source = g.Name, g.Node
		}
		if s, ok := states[id]; ok {
			row.LastSync, row.NextSync, row.Seconds, row.Failures, row.Error, row.Running = when(s.LastSync), when(s.NextSync), s.Duration, s.FailCount, s.Error, s.PID > 0
		}
		rows = append(rows, row)
	}

	return rows, nil
}

// replicationJob is one job, or an error naming where they are listed when there is none of that id.
func replicationJob(ctx context.Context, r *registry, job string) (*replicationRow, error) {
	all, err := replicationJobs(ctx, r)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(all, func(j replicationRow) bool { return j.Job == job }); i >= 0 {
		return &all[i], nil
	}

	return nil, fmt.Errorf("there is no replication job %q: replication_list lists them", job)
}

// clusterGuestRows are the cluster's guests by id, as the cluster's list of them gives them.
func clusterGuestRows(ctx context.Context, r *registry) (map[int64]guestRow, error) {
	rows, err := guestRows(ctx, r)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]guestRow, len(rows))
	for _, g := range rows {
		out[g.VMID] = g
	}

	return out, nil
}

// replicationOut is what a tool that makes, changes or runs a replication job answers.
type replicationOut struct {
	changed
	Job *replicationRow `json:"job,omitempty" jsonschema:"the job once made, changed or run; none on a dry run"`
}

func registerReplicationTools(r *registry) {
	type replicationListIn struct {
		Log string `json:"log,omitempty" jsonschema:"also show this job's last run's log, by its id: 100-0"`
		mcpregistry.PageIn
	}
	type replicationListOut struct {
		Jobs []replicationRow `json:"jobs"          jsonschema:"by id"`
		Log  []string         `json:"log,omitempty" jsonschema:"the last run's log of the job asked for, line by line"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "replication_list",
		Description: "List the replication jobs that copy guests' disks to another node on a schedule, so a guest can start there from its last copy: each with its schedule, when it last copied and runs next, and why its last run failed. On asking, it shows one job's last run's log.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in replicationListIn) (*mcp.CallToolResult, replicationListOut, error) {
		var out replicationListOut
		rows, err := replicationJobs(ctx, r)
		if err != nil {
			return nil, out, err
		}
		out.Jobs, out.PageOut = mcpregistry.Page(rows, in.PageIn)
		if in.Log == "" {
			return nil, out, nil
		}

		job, err := replicationJob(ctx, r, in.Log)
		switch {
		case err != nil:
			return nil, out, err
		case job.Source == "":
			return nil, out, fmt.Errorf("the guest replication job %s copies is not in the cluster, so there is no node to ask for its log", in.Log)
		}
		res, err := r.pve.GetNodesByNodeReplicationByIdLog(ctx, job.Source, in.Log)
		if err != nil {
			return nil, out, fmt.Errorf("reading the log of replication job %s: %w", in.Log, err)
		}
		lines := slices.Clone(res.Answer)
		slices.SortFunc(lines, func(a, b pve.GetNodesByNodeReplicationByIdLogAnswer) int { return cmp.Compare(a.N, b.N) })
		out.Log = make([]string, 0, len(lines))
		for _, l := range lines {
			out.Log = append(out.Log, l.T)
		}

		return nil, out, nil
	})

	type replicationCreateIn struct {
		Guest    string `json:"guest"              jsonschema:"the guest whose disks it copies, by name or id"`
		Target   string `json:"target"             jsonschema:"the node it copies them to, which must not be the guest's own"`
		Schedule string `json:"schedule,omitempty" jsonschema:"when it runs, as PVE writes a calendar event: */15 for every quarter hour, the default, or 22:30 for each night"`
		Rate     string `json:"rate,omitempty"     jsonschema:"the most it copies a second, in megabytes, as 50; as fast as it can unless given"`
		Enabled  *bool  `json:"enabled,omitempty"  jsonschema:"whether it runs; it does unless this is false"`
		Comment  string `json:"comment,omitempty"`
		DryRun   bool   `json:"dry_run,omitempty"  jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "replication_create",
		Description: "Make a replication job copying a guest's disks to another node on a schedule; its disks must be on storage that can copy them so, as ZFS. A job for that guest and node already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in replicationCreateIn) (*mcp.CallToolResult, replicationOut, error) {
		out := replicationOut{Changes: []string{}, DryRun: in.DryRun}
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		if err := nodeInCluster(ctx, r, in.Target); err != nil {
			return nil, out, err
		}
		if in.Target == g.Node {
			return nil, out, fmt.Errorf("%s is on %s already: name another node to copy it to", g.named(), in.Target)
		}
		jobs, err := replicationJobs(ctx, r)
		if err != nil {
			return nil, out, err
		}

		used := []string{}
		for i, j := range jobs {
			switch {
			case j.VMID == g.VMID && j.Target == in.Target:
				out.Job = &jobs[i]
				out.noted("nothing needed doing: the job %s copies %s to %s already", j.Job, g.named(), in.Target)

				return nil, out, nil
			case j.VMID == g.VMID:
				used = append(used, j.Job)
			}
		}
		id := ""
		for n := 0; id == ""; n++ {
			if candidate := fmt.Sprintf("%d-%d", g.VMID, n); !slices.Contains(used, candidate) {
				id = candidate
			}
		}

		send := map[string]string{"id": id, "type": "local", "target": in.Target, "schedule": in.Schedule, "rate": in.Rate, "comment": in.Comment}
		if in.Enabled != nil && !*in.Enabled {
			send["disable"] = "1"
		}
		maps.DeleteFunc(send, func(_, v string) bool { return v == "" })
		out.did("would make the job %s copying %s to %s %s", "made the job %s copying %s to %s %s", id, g.named(), in.Target, cmp.Or(in.Schedule, "*/15"))
		if in.DryRun {
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/replication", send, nil); err != nil {
			return nil, out, fmt.Errorf("making the replication job for %s: %w", g.named(), err)
		}
		out.Job, err = replicationJob(ctx, r, id)

		return nil, out, err
	})

	type replicationUpdateIn struct {
		Job      string            `json:"job"                jsonschema:"its id, as replication_list gives it"`
		Settings map[string]string `json:"settings,omitempty" jsonschema:"settings to set by PVE's names: schedule, rate, comment, and disable as 1 or 0"`
		Remove   []string          `json:"remove,omitempty"   jsonschema:"settings to take away, as rate to copy as fast as it can"`
		DryRun   bool              `json:"dry_run,omitempty"  jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "replication_update",
		Description: "Change a replication job's schedule, its speed limit or comment, or pause it, by PVE's names for them. Each change is said with what it was; what is already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in replicationUpdateIn) (*mcp.CallToolResult, replicationOut, error) {
		out := replicationOut{Changes: []string{}, DryRun: in.DryRun}
		given, err := merged(in.Settings, nil)
		if err != nil {
			return nil, out, err
		}
		if _, err := replicationJob(ctx, r, in.Job); err != nil {
			return nil, out, err
		}
		path := "/cluster/replication/" + url.PathEscape(in.Job)
		have, err := entryAt(ctx, r, path)
		if err != nil {
			return nil, out, fmt.Errorf("reading the replication job %s: %w", in.Job, err)
		}

		if _, err := out.changeEntry(ctx, r, "replication job "+in.Job, path, have, given, in.Remove); err != nil || in.DryRun {
			return nil, out, err
		}
		out.Job, err = replicationJob(ctx, r, in.Job)

		return nil, out, err
	})

	type replicationDeleteIn struct {
		Job     string `json:"job"               jsonschema:"its id, as replication_list gives it"`
		Keep    bool   `json:"keep,omitempty"    jsonschema:"keep the copy of the guest's disks on the target node; it is removed unless this is true"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type replicationDeleteOut struct {
		removal
		Job string `json:"job"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "replication_delete",
		Description: "Remove a replication job, and unless kept the copy of the guest's disks on the other node; PVE does it on the job's next run, within a minute. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in replicationDeleteIn) (*mcp.CallToolResult, replicationDeleteOut, error) {
		out := replicationDeleteOut{Job: in.Job}
		have, err := replicationJob(ctx, r, in.Job)
		if err != nil {
			return nil, out, err
		}

		out.goes("the job %s copying %s to %s", in.Job, cmp.Or(have.Name, strconv.FormatInt(have.VMID, 10)), have.Target)
		if !in.Keep {
			out.goes("its copy of the guest's disks on %s", have.Target)
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, "/cluster/replication/"+url.PathEscape(in.Job), url.Values{"keep": {flagText(in.Keep)}}); err != nil {
			return nil, out, fmt.Errorf("removing the replication job %s: %w", in.Job, err)
		}
		out.done()
		out.Note = "PVE removes it on its next run, within a minute"

		return nil, out, nil
	})

	type replicationRunIn struct {
		Job  string `json:"job"            jsonschema:"its id, as replication_list gives it"`
		Wait int    `json:"wait,omitempty" jsonschema:"seconds to wait for it to end, 600 at most: 0 waits two minutes, less than 0 not at all"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "replication_run",
		Description: "Run a replication job now rather than at its next time, as before moving a guest, and wait for it to end. It says when it last copied and why it failed, if it did.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in replicationRunIn) (*mcp.CallToolResult, replicationOut, error) {
		out := replicationOut{Changes: []string{}}
		have, err := replicationJob(ctx, r, in.Job)
		switch {
		case err != nil:
			return nil, out, err
		case have.Source == "":
			return nil, out, fmt.Errorf("the guest of %s is not in the cluster's list", in.Job)
		}
		status := "/nodes/" + url.PathEscape(have.Source) + "/replication/" + url.PathEscape(in.Job)
		var before replicationState
		if err := readCall(ctx, r.pve, status+"/status", &before); err != nil {
			return nil, out, fmt.Errorf("reading how %s last ran: %w", in.Job, err)
		}

		var ignored json.RawMessage
		if err := settingsCall(ctx, r.pve, http.MethodPost, status+"/schedule_now", map[string]string{}, &ignored); err != nil {
			return nil, out, fmt.Errorf("running %s now: %w", in.Job, err)
		}
		out.did("", "ran %s now", in.Job)

		deadline := time.Now().Add(mcpregistry.WaitFor(min(in.Wait, 600), 2*time.Minute))
		for time.Now().Before(deadline) {
			var now replicationState
			if readCall(ctx, r.pve, status+"/status", &now) == nil && now.LastTry > before.LastTry && now.PID == 0 {
				break
			}
			select {
			case <-ctx.Done():
				return nil, out, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		if out.Job, err = replicationJob(ctx, r, in.Job); err != nil {
			return nil, out, err
		}
		switch {
		case out.Job.Error != "":
			return nil, out, fmt.Errorf("%s failed: %s", in.Job, strings.TrimSpace(out.Job.Error))
		case out.Job.Running || time.Now().After(deadline):
			out.noted("it had not ended when the wait was over: replication_list says how it went")
		}

		return nil, out, nil
	})
}

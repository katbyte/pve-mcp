package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// What a node's updates change, as their changelogs say, and the updates and installs it has had.

// updateChangelog is what the packages built from one source say they change, newest first.
type updateChangelog struct {
	Source   string           `json:"source"            jsonschema:"the source the packages are built from"`
	Packages []string         `json:"packages"          jsonschema:"the packages, each with the version it goes from and to"`
	Entries  []changelogEntry `json:"entries,omitempty" jsonschema:"each version's entry, newest first"`
	Error    string           `json:"error,omitempty"   jsonschema:"why its changelog could not be read"`
}

// changelogEntry is one version's entry in a changelog.
type changelogEntry struct {
	Version string `json:"version"`
	Date    string `json:"date,omitempty"`
	Urgency string `json:"urgency,omitempty"`
	Changes string `json:"changes"           jsonschema:"what the entry says changed"`
}

// packageMove is a package's change as said: bash 5.2.37-1 to 5.2.37-2, or what was done to it when it was not moved between versions.
func packageMove(name, action, from, to string) string {
	switch {
	case from != "" && to != "":
		return fmt.Sprintf("%s %s to %s", name, from, to)
	case to != "":
		return fmt.Sprintf("%s %s (%s)", name, to, cmp.Or(action, "installed"))
	case from != "":
		return fmt.Sprintf("%s %s (%s)", name, from, cmp.Or(action, "removed"))
	}

	return name
}

// changelogsOf are PVE's changelogs, of waiting updates or of a past run, which it writes alike, by source.
func changelogsOf(answer any) []updateChangelog {
	var raw []struct {
		Source   string `json:"source"`
		Error    string `json:"error"`
		Packages []struct {
			Package    string `json:"package"`
			Action     string `json:"action"`
			OldVersion string `json:"old-version"`
			NewVersion string `json:"new-version"`
		} `json:"packages"`
		Entries []changelogEntry `json:"entries"`
	}
	b, _ := json.Marshal(answer)
	_ = json.Unmarshal(b, &raw)

	out := make([]updateChangelog, 0, len(raw))
	for _, c := range raw {
		row := updateChangelog{Source: c.Source, Packages: []string{}, Entries: c.Entries, Error: c.Error}
		for _, p := range c.Packages {
			row.Packages = append(row.Packages, packageMove(p.Package, p.Action, p.OldVersion, p.NewVersion))
		}
		for i := range row.Entries {
			row.Entries[i].Changes = strings.TrimSpace(row.Entries[i].Changes)
		}
		out = append(out, row)
	}
	sortedBy(out, func(c updateChangelog) string { return c.Source })

	return out
}

// pendingChangelogs are what a node's waiting updates change, by source.
func pendingChangelogs(ctx context.Context, r *registry, node string) ([]updateChangelog, error) {
	res, err := r.pve.GetNodesByNodeAptUpdateChangelogs(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("reading the changelogs of %s's updates: %w", node, err)
	}

	return changelogsOf(res.Answer), nil
}

// updateRun is one time a node's packages were installed, updated or removed.
type updateRun struct {
	Started  string   `json:"started"           jsonschema:"when it began, which node_update_history takes as run to show its log"`
	Ended    string   `json:"ended,omitempty"   jsonschema:"when it finished; none while it runs"`
	Running  bool     `json:"running,omitempty"`
	Command  string   `json:"command,omitempty" jsonschema:"what was run: apt-get dist-upgrade and the like"`
	By       string   `json:"by,omitempty"      jsonschema:"who asked for it"`
	Error    string   `json:"error,omitempty"   jsonschema:"what went wrong, when something did"`
	Packages []string `json:"packages"          jsonschema:"each package it changed, with the version it went from and to"`
	Comment  string   `json:"comment,omitempty"`
	start    int64
	index    int64
}

func registerNodeUpdateHistory(r *registry) {
	type historyIn struct {
		Node    string `json:"node"              jsonschema:"the node, as node_list names it"`
		Package string `json:"package,omitempty" jsonschema:"only the times this package was changed"`
		Run     string `json:"run,omitempty"     jsonschema:"also show this one's log and the changelogs of what it installed, by when it began as listed"`
		mcpregistry.PageIn
	}
	type historyOut struct {
		Node       string            `json:"node"`
		Runs       []updateRun       `json:"runs"                 jsonschema:"newest first"`
		Log        string            `json:"log,omitempty"        jsonschema:"the run asked for's output, as it was shown when it ran"`
		Changelogs []updateChangelog `json:"changelogs,omitempty" jsonschema:"what the run asked for's packages changed, by source"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_update_history",
		Description: "List the times a node's packages were installed, updated or removed, newest first, with what was run, by whom, and each package's versions. Given one by when it began, it also shows its output and what its packages' changelogs say.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in historyIn) (*mcp.CallToolResult, historyOut, error) {
		out := historyOut{Node: in.Node, Runs: []updateRun{}}
		if err := nodeInCluster(ctx, r, in.Node); err != nil {
			return nil, out, err
		}
		res, err := r.pve.GetNodesByNodeAptHistory(ctx, in.Node, pve.GetNodesByNodeAptHistoryOptions{Package: in.Package})
		if err != nil {
			return nil, out, fmt.Errorf("reading %s's update history: %w", in.Node, err)
		}

		rows := make([]updateRun, 0, len(res.Answer))
		for _, h := range res.Answer {
			row := updateRun{Started: when(h.StartTime), Running: bool(h.Running), Command: h.CommandLine, By: h.RequestedBy, Error: h.Error, Comment: h.Comment, Packages: []string{}, start: h.StartTime, index: h.StartIndex}
			if h.EndTime > 0 {
				row.Ended = when(h.EndTime)
			}
			for _, p := range h.Packages {
				row.Packages = append(row.Packages, packageMove(p.Package, p.Action, p.OldVersion, p.NewVersion))
			}
			rows = append(rows, row)
		}
		slices.SortStableFunc(rows, func(a, b updateRun) int { return int(b.start - a.start) })
		out.Runs, out.PageOut = mcpregistry.Page(rows, in.PageIn)
		if in.Run == "" {
			return nil, out, nil
		}

		i := slices.IndexFunc(rows, func(u updateRun) bool { return u.Started == in.Run })
		if i < 0 {
			return nil, out, fmt.Errorf("%s has no run begun at %q: give one's started as listed", in.Node, in.Run)
		}
		run := rows[i]
		log, err := r.pve.GetNodesByNodeAptTermlog(ctx, in.Node, pve.GetNodesByNodeAptTermlogOptions{StartTime: &run.start, StartIndex: &run.index})
		if err != nil {
			return nil, out, fmt.Errorf("reading the log of %s's run begun at %s: %w", in.Node, in.Run, err)
		}
		if log.Answer != nil {
			out.Log = *log.Answer
		}
		changes, err := r.pve.GetNodesByNodeAptTransactionChangelogs(ctx, in.Node, pve.GetNodesByNodeAptTransactionChangelogsOptions{StartTime: &run.start, StartIndex: &run.index})
		if err != nil {
			return nil, out, fmt.Errorf("reading the changelogs of %s's run begun at %s: %w", in.Node, in.Run, err)
		}
		out.Changelogs = changelogsOf(changes.Answer)

		return nil, out, nil
	})
}

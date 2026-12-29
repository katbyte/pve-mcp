package tools

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// defaultSnapshotDays is how old a snapshot may be before audit_guests reports it, unless told otherwise.
const defaultSnapshotDays = 30

// guestAudit looks at the guests: one left locked, one high availability cannot run, one set to start with its node that is stopped, and snapshots
// kept long past the change they were taken for.
type guestAudit struct {
	snapshotDays int
	now          time.Time
}

func (a guestAudit) run(ctx context.Context, r *registry) (*findings, error) {
	days := cmp.Or(a.snapshotDays, defaultSnapshotDays)

	guests, err := guestRows(ctx, r)
	if err != nil {
		return nil, err
	}

	f := &findings{}
	jobs, err := replicationJobs(ctx, r)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		if j.Enabled && (j.Failures > 0 || j.Error != "") {
			f.add(warning, "replication_failing", "guest", strconv.FormatInt(j.VMID, 10), j.Source, fmt.Sprintf("replication job %s of guest %d (%s) to %s has failed %d times in a row: %s; its copy there is as old as its last good run, %s", j.Job, j.VMID, j.Name, j.Target, j.Failures, j.Error, cmp.Or(j.LastSync, "never")))
		}
	}
	for _, g := range guests {
		f.checked++
		id := strconv.FormatInt(g.VMID, 10)
		ref := guestRef{VMID: g.VMID, Name: g.Name, Type: g.Type, Node: g.Node}

		if g.Status == "unknown" {
			// its node does not answer, which audit_nodes reports; nothing more can be asked of it
			continue
		}
		if g.Lock != "" {
			f.add(warning, "guest_locked", "guest", id, g.Node, fmt.Sprintf("guest %d (%s) is locked for %s: while it is, it cannot be started, changed or backed up; a lock left behind by a task that ended is removed on the node with qm unlock or pct unlock", g.VMID, g.Name, g.Lock))
		}
		if g.HAState == "error" {
			f.add(critical, "ha_error", "guest", id, g.Node, fmt.Sprintf("high availability could not run guest %d (%s) and has given up on it: it stays as it is until the error is cleared", g.VMID, g.Name))
		}

		if g.Status == "stopped" && !g.Template {
			config, err := guestConfig(ctx, r.pve, ref)
			if err != nil {
				return nil, err
			}
			if config["onboot"] == "1" {
				f.add(warning, "onboot_stopped", "guest", id, g.Node, fmt.Sprintf("guest %d (%s) is set to start with its node, and is stopped", g.VMID, g.Name))
			}
		}

		snapshots, err := snapshotsOf(ctx, r, ref)
		if err != nil {
			return nil, err
		}
		for _, s := range snapshots {
			taken, err := time.Parse(time.RFC3339, s.Taken)
			if err != nil || a.now.Sub(taken) < time.Duration(days)*24*time.Hour {
				continue
			}
			f.add(notice, "snapshot_old", "guest", id, g.Node, fmt.Sprintf("guest %d (%s) keeps snapshot %s, taken %s: an old snapshot holds every change since, and slows the guest's disks", g.VMID, g.Name, s.Snapshot, s.Taken))
		}
	}

	return f, nil
}

func registerGuestAudit(r *registry) {
	type guestAuditIn struct {
		SnapshotDays int `json:"snapshot_days,omitempty" jsonschema:"how old a snapshot may be, in days, before it is reported; 30 unless given"`
		mcpregistry.PageIn
	}
	add(r, readTool, &mcp.Tool{
		Name:        "audit_guests",
		Description: "Find guests in trouble: one left locked, one high availability gave up on, one set to start with its node that is stopped, and snapshots kept long after the change they were taken for.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestAuditIn) (*mcp.CallToolResult, auditOut, error) {
		f, err := guestAudit{snapshotDays: in.SnapshotDays, now: time.Now()}.run(ctx, r)
		if err != nil {
			return nil, auditOut{}, err
		}

		return nil, f.answer(in.PageIn), nil
	})
}

package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/katbyte/pandorest/client"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// snapshotRow is one of a guest's snapshots.
type snapshotRow struct {
	Snapshot    string `json:"snapshot"              jsonschema:"the snapshot's name"`
	Taken       string `json:"taken,omitempty"       jsonschema:"when it was taken"`
	Parent      string `json:"parent,omitempty"      jsonschema:"the snapshot it was taken after"`
	Description string `json:"description,omitempty" jsonschema:"what it was taken for, as written"`
	Memory      bool   `json:"memory"                jsonschema:"for a virtual machine, whether it holds what was in memory, so going back to it resumes the machine running"`
}

// snapshotName is what PVE takes as a snapshot's name.
var snapshotName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{1,39}$`)

// snapshotsOf are a guest's snapshots, oldest first. PVE lists the guest as it is now as one named current, which is left out.
func snapshotsOf(ctx context.Context, r *registry, g guestRef) ([]snapshotRow, error) {
	rows := []snapshotRow{}
	if g.Type == typeContainer {
		res, err := r.pve.GetNodesByNodeLxcByVmidSnapshot(ctx, g.Node, g.VMID)
		if err != nil {
			return nil, fmt.Errorf("listing the snapshots of guest %d: %w", g.VMID, err)
		}
		for _, s := range res.Answer {
			rows = append(rows, snapshotRow{Snapshot: s.Name, Taken: when(s.Snaptime), Parent: s.Parent, Description: strings.TrimSpace(s.Description)})
		}
	} else {
		res, err := r.pve.GetNodesByNodeQemuByVmidSnapshot(ctx, g.Node, g.VMID)
		if err != nil {
			return nil, fmt.Errorf("listing the snapshots of guest %d: %w", g.VMID, err)
		}
		for _, s := range res.Answer {
			rows = append(rows, snapshotRow{Snapshot: s.Name, Taken: when(s.Snaptime), Parent: s.Parent, Description: strings.TrimSpace(s.Description), Memory: bool(s.Vmstate)})
		}
	}

	out := rows[:0]
	for _, s := range rows {
		if s.Snapshot != "current" {
			out = append(out, s)
		}
	}
	sortedBy(out, func(s snapshotRow) string { return s.Taken })

	return out, nil
}

// snapshotChange starts a snapshot task for a guest and waits for it, and is the task and the guest's snapshots once it ended or the wait was over.
func snapshotChange(ctx context.Context, r *registry, g guestRef, wait int, start func() (*string, error)) (*taskRow, []snapshotRow, error) {
	upid, err := start()
	if err != nil {
		return nil, nil, fmt.Errorf("guest %s: %w", g.named(), err)
	}
	if upid == nil || *upid == "" {
		return nil, nil, fmt.Errorf("guest %s: the PVE did not say which task it started", g.named())
	}

	row, err := waitForTask(ctx, r, *upid, mcpregistry.WaitFor(min(wait, 600), 2*time.Minute))
	if err != nil {
		return &row, nil, err
	}
	snapshots, err := snapshotsOf(ctx, r, g)

	return &row, snapshots, err
}

// snapshotOf is one of a guest's snapshots, by name; one it does not have is refused, naming those it has.
func snapshotOf(ctx context.Context, r *registry, g guestRef, name string) (snapshotRow, error) {
	have, err := snapshotsOf(ctx, r, g)
	if err != nil {
		return snapshotRow{}, err
	}

	names := []string{}
	for _, s := range have {
		if s.Snapshot == name {
			return s, nil
		}
		names = append(names, s.Snapshot)
	}

	return snapshotRow{}, missing{fmt.Errorf("guest %s has no snapshot %q; it has %s", g.named(), name, cmp.Or(strings.Join(names, ", "), "none"))}
}

// takeSnapshot starts taking a snapshot of a guest, with its memory when asked, and is the task's id.
func takeSnapshot(ctx context.Context, r *registry, g guestRef, name, description string, memory bool) (*string, error) {
	if g.Type == typeContainer {
		res, err := r.pve.PostNodesByNodeLxcByVmidSnapshot(ctx, g.Node, g.VMID, pve.PostNodesByNodeLxcByVmidSnapshotRequest{Snapname: name, Description: description})

		return res.Answer, err
	}

	req := pve.PostNodesByNodeQemuByVmidSnapshotRequest{Snapname: name, Description: description}
	if memory {
		req.Vmstate = new(client.Flag(true))
	}
	res, err := r.pve.PostNodesByNodeQemuByVmidSnapshot(ctx, g.Node, g.VMID, req)

	return res.Answer, err
}

// rollBack starts putting a guest back to one of its snapshots, and is the task's id.
func rollBack(ctx context.Context, r *registry, g guestRef, name string) (*string, error) {
	if g.Type == typeContainer {
		res, err := r.pve.PostNodesByNodeLxcByVmidSnapshotBySnapnameRollback(ctx, g.Node, g.VMID, name, pve.PostNodesByNodeLxcByVmidSnapshotBySnapnameRollbackRequest{})

		return res.Answer, err
	}

	res, err := r.pve.PostNodesByNodeQemuByVmidSnapshotBySnapnameRollback(ctx, g.Node, g.VMID, name, pve.PostNodesByNodeQemuByVmidSnapshotBySnapnameRollbackRequest{})

	return res.Answer, err
}

// removeSnapshot starts removing one of a guest's snapshots, and is the task's id.
func removeSnapshot(ctx context.Context, r *registry, g guestRef, name string) (*string, error) {
	if g.Type == typeContainer {
		res, err := r.pve.DeleteNodesByNodeLxcByVmidSnapshotBySnapname(ctx, g.Node, g.VMID, name)

		return res.Answer, err
	}

	res, err := r.pve.DeleteNodesByNodeQemuByVmidSnapshotBySnapname(ctx, g.Node, g.VMID, name)

	return res.Answer, err
}

func registerSnapshotTools(r *registry) {
	type snapshotListIn struct {
		Guest string `json:"guest" jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		mcpregistry.PageIn
	}
	type snapshotListOut struct {
		Snapshots []snapshotRow `json:"snapshots" jsonschema:"oldest first"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "guest_snapshot_list",
		Description: "List a guest's snapshots, oldest first: when each was taken, what for, and whether it holds a virtual machine's memory. A snapshot is kept beside the guest's disks, and is no backup.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in snapshotListIn) (*mcp.CallToolResult, snapshotListOut, error) {
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, snapshotListOut{}, err
		}

		rows, err := snapshotsOf(ctx, r, g)
		if err != nil {
			return nil, snapshotListOut{}, err
		}

		out := snapshotListOut{}
		out.Snapshots, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, nil
	})

	type snapshotCreateIn struct {
		Guest       string `json:"guest"                 jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		Snapshot    string `json:"snapshot"              jsonschema:"the new snapshot's name: a letter, then letters, digits, - and _, up to 40 in all"`
		Description string `json:"description,omitempty" jsonschema:"what it is taken for"`
		Memory      bool   `json:"memory,omitempty"      jsonschema:"for a running virtual machine, keep what is in its memory too, so going back resumes it running; slower, and as big as its memory"`
		Wait        int    `json:"wait,omitempty"        jsonschema:"seconds to wait for it to finish, at most 600; 120 unless given"`
		DryRun      bool   `json:"dry_run,omitempty"     jsonschema:"say what would be taken and take nothing"`
	}
	type snapshotCreateOut struct {
		changed
		Task      *taskRow      `json:"task,omitempty"      jsonschema:"the task that takes it, which task_get and task_log follow"`
		Snapshots []snapshotRow `json:"snapshots,omitempty" jsonschema:"the guest's snapshots once it is taken, oldest first"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_snapshot_create",
		Description: "Take a snapshot of a guest, to go back to if a change goes wrong. The guest keeps running. Its storage must take snapshots: a raw disk in a folder does not.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in snapshotCreateIn) (*mcp.CallToolResult, snapshotCreateOut, error) {
		out := snapshotCreateOut{Changes: []string{}, DryRun: in.DryRun}
		if !snapshotName.MatchString(in.Snapshot) {
			return nil, out, fmt.Errorf("snapshot %q: a name is a letter, then letters, digits, - and _, up to 40 in all", in.Snapshot)
		}
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		if g.Type == typeContainer && in.Memory {
			return nil, out, errors.New("a container's snapshot cannot hold its memory: take it without memory")
		}
		switch _, serr := snapshotOf(ctx, r, g, in.Snapshot); {
		case serr == nil:
			return nil, out, fmt.Errorf("guest %s already has a snapshot %q: give the new one another name", g.named(), in.Snapshot)
		case !isMissing(serr):
			return nil, out, serr
		}

		with := ""
		if in.Memory {
			with = ", with its memory"
		}
		if in.DryRun {
			out.did("would take the snapshot %s of %s%s", "", in.Snapshot, g.named(), with)

			return nil, out, nil
		}

		out.Task, out.Snapshots, err = snapshotChange(ctx, r, g, in.Wait, func() (*string, error) {
			return takeSnapshot(ctx, r, g, in.Snapshot, in.Description, in.Memory)
		})
		if err == nil {
			out.did("", "took the snapshot %s of %s%s", in.Snapshot, g.named(), with)
		}

		return nil, out, err
	})

	type snapshotNamedIn struct {
		Guest    string `json:"guest"             jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		Snapshot string `json:"snapshot"          jsonschema:"the snapshot, by name, as guest_snapshot_list gives it"`
		Wait     int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to finish, at most 600; 120 unless given"`
		Confirm  bool   `json:"confirm,omitempty" jsonschema:"do it: without this the answer says what would be lost and nothing changes"`
	}
	type snapshotRollbackOut struct {
		Snapshot   string        `json:"snapshot"            jsonschema:"the snapshot gone back to"`
		WouldGo    []string      `json:"would_go,omitempty"  jsonschema:"what going back loses; absent once it has gone back"`
		RolledBack bool          `json:"rolled_back"         jsonschema:"whether the guest was put back: without confirm it is not"`
		Note       string        `json:"note,omitempty"      jsonschema:"anything more going back needs said, such as what confirm does"`
		Task       *taskRow      `json:"task,omitempty"      jsonschema:"the task that puts it back, which task_get and task_log follow"`
		Snapshots  []snapshotRow `json:"snapshots,omitempty" jsonschema:"the guest's snapshots once it is put back, oldest first"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_snapshot_rollback",
		Description: "Put a guest back as it was when a snapshot was taken: everything written since is lost, and the guest is stopped unless the snapshot holds its memory. The snapshot itself is kept. Without confirm the answer says what would be lost and changes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in snapshotNamedIn) (*mcp.CallToolResult, snapshotRollbackOut, error) {
		out := snapshotRollbackOut{Snapshot: in.Snapshot}
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		snap, err := snapshotOf(ctx, r, g, in.Snapshot)
		if err != nil {
			return nil, out, err
		}

		out.WouldGo = append(out.WouldGo, fmt.Sprintf("everything written to %s since %s, when the snapshot was taken", g.named(), cmp.Or(snap.Taken, "the snapshot was taken")))
		// what a guest is running is lost going back to a snapshot without memory, so it is never gone back to unread
		now, err := guestState(ctx, r, g)
		if err != nil {
			return nil, out, err
		}
		if now == "running" && !snap.Memory {
			out.WouldGo = append(out.WouldGo, fmt.Sprintf("what %s is running now: the snapshot holds no memory, so it is left stopped", g.named()))
		}
		if !in.Confirm {
			out.Note = "nothing changed: confirm goes back"

			return nil, out, nil
		}

		out.Task, out.Snapshots, err = snapshotChange(ctx, r, g, in.Wait, func() (*string, error) {
			return rollBack(ctx, r, g, in.Snapshot)
		})
		if err == nil && out.Task.Status != "running" {
			out.RolledBack, out.WouldGo = true, nil
		}

		return nil, out, err
	})

	type snapshotDeleteOut struct {
		Snapshot string `json:"snapshot" jsonschema:"the snapshot removed"`
		removal
		Task      *taskRow      `json:"task,omitempty"      jsonschema:"the task that removes it, which task_get and task_log follow"`
		Snapshots []snapshotRow `json:"snapshots,omitempty" jsonschema:"the guest's snapshots once it is removed, oldest first; absent when it has none left"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "guest_snapshot_delete",
		Description: "Remove one of a guest's snapshots for good, giving back the space it held. The guest as it is now is not touched. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in snapshotNamedIn) (*mcp.CallToolResult, snapshotDeleteOut, error) {
		out := snapshotDeleteOut{Snapshot: in.Snapshot}
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		snap, err := snapshotOf(ctx, r, g, in.Snapshot)
		if err != nil {
			return nil, out, err
		}

		out.goes("the snapshot %s of %s, taken %s: %s can no longer go back to it", snap.Snapshot, g.named(), cmp.Or(snap.Taken, "at a time PVE does not say"), g.named())
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}

		out.Task, out.Snapshots, err = snapshotChange(ctx, r, g, in.Wait, func() (*string, error) {
			return removeSnapshot(ctx, r, g, in.Snapshot)
		})
		if err == nil && out.Task.Status != "running" {
			out.done()
		}

		return nil, out, err
	})
	type snapshotUpdateIn struct {
		Guest       string `json:"guest"             jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		Snapshot    string `json:"snapshot"          jsonschema:"the snapshot, by name, as guest_snapshot_list gives it"`
		Description string `json:"description"       jsonschema:"what it was taken for, in place of what is written now; empty takes it away"`
		DryRun      bool   `json:"dry_run,omitempty" jsonschema:"say what would change and change nothing"`
	}
	type snapshotUpdateOut struct {
		changed
		Snapshots []snapshotRow `json:"snapshots,omitempty" jsonschema:"the guest's snapshots once changed, oldest first"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_snapshot_update",
		Description: "Write what a guest's snapshot was taken for, in place of what it says now. Only the words change: what the snapshot holds stays as it was.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in snapshotUpdateIn) (*mcp.CallToolResult, snapshotUpdateOut, error) {
		out := snapshotUpdateOut{Changes: []string{}, DryRun: in.DryRun}
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		snap, err := snapshotOf(ctx, r, g, in.Snapshot)
		if err != nil {
			return nil, out, err
		}

		description := strings.TrimSpace(in.Description)
		switch description {
		case snap.Description:
			out.noted("nothing needed doing: the snapshot %s of %s already says so", in.Snapshot, g.named())

			return nil, out, nil
		case "":
			out.did("would take away what the snapshot %s of %s says", "took away what the snapshot %s of %s says", in.Snapshot, g.named())
		default:
			out.did("would write %q on the snapshot %s of %s", "wrote %q on the snapshot %s of %s", description, in.Snapshot, g.named())
		}
		if in.DryRun {
			return nil, out, nil
		}

		// sent whole, as an empty description is how it is taken away, and the client leaves an empty one out
		if err := settingsCall(ctx, r.pve, http.MethodPut, guestPath(g)+"/snapshot/"+url.PathEscape(in.Snapshot)+"/config", map[string]string{"description": description}, nil); err != nil {
			return nil, out, fmt.Errorf("changing the snapshot %s of %s: %w", in.Snapshot, g.named(), err)
		}
		out.Snapshots, err = snapshotsOf(ctx, r, g)

		return nil, out, err
	})
}

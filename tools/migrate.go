package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/katbyte/pandorest/client"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// guestMigrateIn is what moving a guest to another node takes.
type guestMigrateIn struct {
	Guest   string `json:"guest"             jsonschema:"the guest, by id (100) or by name where no other guest has it"`
	Node    string `json:"node"              jsonschema:"the node to move it to"`
	Online  bool   `json:"online,omitempty"  jsonschema:"for a running virtual machine: move it while it runs. Without it a running one is refused"`
	Restart bool   `json:"restart,omitempty" jsonschema:"for a running container: shut it down, move it, and start it on the other node. Without it a running one is refused"`
	Wait    int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to finish, at most 600; 300 unless given, and 0 is the 300"`
	DryRun  bool   `json:"dry_run,omitempty" jsonschema:"say what would be done and do nothing"`
}

// migrateRisk is what the person is told is at stake in moving a guest, unless the call says more (migrateAsked).
const migrateRisk = "It can be moved back the same way."

// migrateAsked has the question about a move say what that move costs: a running container is down while it moves, and a machine moved with online
// goes on running.
func migrateAsked(_ context.Context, call mcpregistry.AskedCall) (mcpregistry.AskedCall, error) {
	var in guestMigrateIn
	if err := json.Unmarshal(call.Arguments, &in); err != nil {
		return call, fmt.Errorf("the move's arguments did not read: %w", err)
	}

	switch {
	case in.Restart:
		call.Risk = "The container is down while it moves."
	case in.Online:
		call.Risk = "It keeps running while it moves."
	default:
	}

	return call, nil
}

// guestMigrateOut is what moving a guest did, the task that did it, and where the guest is now.
type guestMigrateOut struct {
	changed
	Task *taskRow `json:"task,omitempty" jsonschema:"the task that moves it, which task_get and task_log follow; none when nothing was done"`
	Node string   `json:"node"           jsonschema:"the node the guest is on now"`
}

// migration is what PVE says of moving a guest to a node before it is moved: whether it may, why not, whether it runs, and its disks kept on the
// node alone.
type migration struct {
	allowed    bool
	why        []string
	running    bool
	localDisks int
}

// migrationOf asks PVE whether a guest may move to a node.
func migrationOf(ctx context.Context, r *registry, g guestRef, target string) (migration, error) {
	if g.Type == typeContainer {
		res, err := r.pve.GetNodesByNodeLxcByVmidMigrate(ctx, g.Node, g.VMID, pve.GetNodesByNodeLxcByVmidMigrateOptions{Target: target})
		if err != nil {
			return migration{}, fmt.Errorf("asking whether %s may move to %s: %w", g.named(), target, err)
		}

		m := migration{allowed: slices.Contains(res.AllowedNodes, target), running: bool(res.Running)}
		if no, ok := res.NotAllowedNodes[target]; ok {
			for _, ha := range no.BlockingHaResources {
				m.why = append(m.why, "high availability resource "+ha.Sid+" is in the way: "+ha.Cause)
			}
			if id := no.GuestIdentityUnsupported; id != nil {
				m.why = append(m.why, tooOld(target, id.Version, id.RequiredVersion))
			}
		}

		return m, nil
	}

	res, err := r.pve.GetNodesByNodeQemuByVmidMigrate(ctx, g.Node, g.VMID, pve.GetNodesByNodeQemuByVmidMigrateOptions{Target: target})
	if err != nil {
		return migration{}, fmt.Errorf("asking whether %s may move to %s: %w", g.named(), target, err)
	}

	m := migration{allowed: slices.Contains(res.AllowedNodes, target), running: bool(res.Running)}
	if no, ok := res.NotAllowedNodes[target]; ok {
		if len(no.UnavailableStorages) > 0 {
			m.why = append(m.why, "its disks are on storage "+target+" does not have: "+strings.Join(no.UnavailableStorages, ", "))
		}
		if len(no.UnavailableResources) > 0 {
			m.why = append(m.why, "it uses hardware "+target+" does not have: "+strings.Join(no.UnavailableResources, ", "))
		}
		for _, ha := range no.BlockingHaResources {
			m.why = append(m.why, "high availability resource "+ha.Sid+" is in the way: "+ha.Cause)
		}
		if id := no.GuestIdentityUnsupported; id != nil {
			m.why = append(m.why, tooOld(target, id.Version, id.RequiredVersion))
		}
	}
	if len(res.LocalResources) > 0 {
		m.allowed = false
		m.why = append(m.why, "it uses hardware of its node's own: "+strings.Join(res.LocalResources, ", "))
	}
	for _, d := range res.LocalDisks {
		if !d.Cdrom && !d.IsUnused {
			m.localDisks++
		}
	}

	return m, nil
}

// tooOld is the reason a guest may not move to a node whose PVE is too old to keep it the same guest there.
func tooOld(node, has, needs string) string {
	return node + " runs Proxmox VE " + cmp.Or(has, "of a version") + ", too old to keep the guest's identity: that needs " + cmp.Or(needs, "a newer one")
}

// moveGuest starts moving a guest, and is the task's id.
func moveGuest(ctx context.Context, r *registry, g guestRef, in guestMigrateIn, localDisks bool) (*string, error) {
	if g.Type == typeContainer {
		req := pve.PostNodesByNodeLxcByVmidMigrateRequest{Target: in.Node}
		if in.Restart {
			req.Restart = new(client.Flag(true))
		}
		res, err := r.pve.PostNodesByNodeLxcByVmidMigrate(ctx, g.Node, g.VMID, req)

		return res.Answer, err
	}

	req := pve.PostNodesByNodeQemuByVmidMigrateRequest{Target: in.Node}
	if in.Online {
		req.Online = new(client.Flag(true))
		// a disk kept on the node alone is copied across only when asked, for a machine that keeps running
		if localDisks {
			req.WithLocalDisks = new(client.Flag(true))
		}
	}
	res, err := r.pve.PostNodesByNodeQemuByVmidMigrate(ctx, g.Node, g.VMID, req)

	return res.Answer, err
}

func registerMigrateTools(r *registry) {
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_migrate",
		Description: "Move a guest to another node of the cluster. A stopped guest is moved as it is, disks and all. A running virtual machine is moved while it runs with online, and a running container is shut down, moved and started again with restart; without them a running guest is refused. PVE is asked first whether it may go, and a guest that may not is refused saying why. One already on the node is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestMigrateIn) (*mcp.CallToolResult, guestMigrateOut, error) {
		out := guestMigrateOut{Changes: []string{}, DryRun: in.DryRun}
		target := strings.TrimSpace(in.Node)
		if target == "" {
			return nil, out, errors.New("node is required: the node to move the guest to")
		}
		in.Node = target

		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		out.Node = g.Node
		if g.Node == target {
			out.noted("nothing needed doing: %s is already on %s", g.named(), target)

			return nil, out, nil
		}

		state, err := clusterOf(ctx, r.pve)
		if err != nil {
			return nil, out, err
		}
		switch n, ok := state.member(target); {
		case !ok:
			return nil, out, fmt.Errorf("the cluster has no node %q: it has %s", target, state.names())
		case !n.Online:
			return nil, out, fmt.Errorf("%s is not online, so nothing can be moved to it", target)
		}

		m, err := migrationOf(ctx, r, g, target)
		if err != nil {
			return nil, out, err
		}
		switch {
		case len(m.why) > 0:
			return nil, out, fmt.Errorf("%s may not move to %s: %s", g.named(), target, strings.Join(m.why, "; "))
		case !m.allowed:
			return nil, out, fmt.Errorf("%s may not move to %s, and PVE does not say why", g.named(), target)
		case m.running && g.Type == typeContainer && !in.Restart:
			return nil, out, fmt.Errorf("%s is a running container, which cannot move while it runs: restart shuts it down, moves it and starts it on %s", g.named(), target)
		case m.running && g.Type != typeContainer && !in.Online:
			return nil, out, fmt.Errorf("%s is running: online moves it while it runs, or guest_shutdown stops it first", g.named())
		}

		how := "stopped"
		switch {
		case m.running && g.Type == typeContainer:
			how = "shutting it down and starting it again there"
		case m.running && m.localDisks > 0:
			how = "while it runs, copying its disks"
		case m.running:
			how = "while it runs"
		}
		if in.DryRun {
			out.did("would move %s from %s to %s, %s", "", g.named(), g.Node, target, how)

			return nil, out, nil
		}

		upid, err := moveGuest(ctx, r, g, in, m.localDisks > 0)
		if err != nil {
			return nil, out, fmt.Errorf("moving %s to %s: %w", g.named(), target, err)
		}
		if upid == nil || *upid == "" {
			return nil, out, fmt.Errorf("moving %s: the PVE did not say which task it started", g.named())
		}
		out.did("", "began moving %s from %s to %s, %s", g.named(), g.Node, target, how)

		row, err := waitForTask(ctx, r, *upid, mcpregistry.WaitFor(min(in.Wait, 600), 5*time.Minute))
		out.Task = &row
		if err != nil {
			return nil, out, err
		}
		if row.Status == "running" {
			out.noted("the task was still running when the wait was over: task_get follows it")
		}
		if now, err := findGuest(ctx, r, in.Guest); err == nil {
			out.Node = now.Node
		}

		return nil, out, nil
	})
}

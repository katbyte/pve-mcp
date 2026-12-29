package tools

import (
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

// guestChangeIn is what starting, stopping and rebooting a guest take.
type guestChangeIn struct {
	Guest  string `json:"guest"             jsonschema:"the guest, by id (100) or by name where no other guest has it"`
	Wait   int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to finish, at most 600; 60 unless given, and 0 is the 60"`
	DryRun bool   `json:"dry_run,omitempty" jsonschema:"say what would be done and do nothing"`
}

// guestChangeOut is what a change did, the task that did it, and the guest's state once it ended or the wait was over.
type guestChangeOut struct {
	changed
	Task   *taskRow `json:"task,omitempty" jsonschema:"the task that makes the change, which task_get and task_log follow; none when nothing was done"`
	Status string   `json:"status"         jsonschema:"the guest's state now: running, stopped, or still changing when the wait was over first"`
}

// guestChange is one of the changes a guest's power takes: what it is called, the state that makes it needless or the one it needs, and the call
// that starts it.
type guestChange struct {
	would, done string
	// already is the state the guest is left alone in; needs are the only states it is made in, and instead what to do in any other
	already, instead string
	needs            []string
	// paused is whether the change is made to a paused virtual machine, which heeds nothing but being stopped, resumed or put to disk
	paused bool
	// machineOnly is whether only a virtual machine takes the change, a container being refused
	machineOnly bool
	start       func(context.Context, guestRef) (*string, error)
}

// The states a virtual machine is in beside running and stopped: PVE says running for one paused, and stopped for one put to disk, which only
// guest_resume brings back as it was.
const (
	statePaused     = "paused"
	stateHibernated = "hibernated"
)

// guestState is a guest's state now: running, stopped, or for a virtual machine paused or hibernated.
func guestState(ctx context.Context, r *registry, g guestRef) (string, error) {
	if g.Type == typeContainer {
		res, err := r.pve.GetNodesByNodeLxcByVmidStatusCurrent(ctx, g.Node, g.VMID)
		if err != nil {
			return "", fmt.Errorf("reading the state of guest %d: %w", g.VMID, err)
		}

		return res.Status, nil
	}

	res, err := r.pve.GetNodesByNodeQemuByVmidStatusCurrent(ctx, g.Node, g.VMID)
	switch {
	case err != nil:
		return "", fmt.Errorf("reading the state of guest %d: %w", g.VMID, err)
	// a machine asleep of its own accord is woken the same way as one paused
	case res.Status == "running" && (res.Qmpstatus == "paused" || res.Qmpstatus == "suspended"):
		return statePaused, nil
	case res.Status == "stopped" && res.Lock == "suspended":
		return stateHibernated, nil
	}

	return res.Status, nil
}

// changeGuest makes a change to a guest that PVE does as a task, unless the guest is already as wanted or it is a dry run, and waits for it.
func changeGuest(ctx context.Context, r *registry, in guestChangeIn, c guestChange) (guestChangeOut, error) {
	g, err := findGuest(ctx, r, in.Guest)
	if err != nil {
		return guestChangeOut{}, err
	}

	out := guestChangeOut{Changes: []string{}, DryRun: in.DryRun}
	if c.machineOnly && g.Type == typeContainer {
		return out, fmt.Errorf("%s is a container, and only a virtual machine is %s", g.named(), c.done)
	}
	if out.Status, err = guestState(ctx, r, g); err != nil {
		return out, err
	}
	switch {
	case c.already != "" && out.Status == c.already:
		out.noted("nothing needed doing: %s is already %s", g.named(), c.already)

		return out, nil
	case c.already == "stopped" && out.Status == stateHibernated:
		out.noted("nothing needed doing: %s is already stopped, with its memory saved to disk: guest_resume brings it back as it was", g.named())

		return out, nil
	case out.Status == statePaused && !c.paused:
		return out, fmt.Errorf("guest %s is paused, and heeds nothing until it is resumed: guest_resume resumes it, and guest_stop stops it", g.named())
	case len(c.needs) > 0 && !slices.Contains(c.needs, out.Status):
		return out, fmt.Errorf("guest %s is %s, and only a %s guest is %s: %s", g.named(), out.Status, strings.Join(c.needs, " or "), c.done, c.instead)
	}
	if in.DryRun {
		out.did("would "+c.would+" %s on %s, which is %s", "", g.named(), g.Node, out.Status)

		return out, nil
	}

	upid, err := c.start(ctx, g)
	if err != nil {
		return out, fmt.Errorf("guest %s: %w", g.named(), err)
	}
	if upid == nil || *upid == "" {
		return out, fmt.Errorf("guest %s: the PVE did not say which task it started", g.named())
	}
	out.did("", c.done+" %s on %s", g.named(), g.Node)

	row, err := waitForTask(ctx, r, *upid, mcpregistry.WaitFor(min(in.Wait, 600), time.Minute))
	out.Task = &row
	if err != nil {
		return out, err
	}
	if row.Status == "running" {
		out.noted("the task was still running when the wait was over: task_get follows it")
	}
	if out.Status, err = guestState(ctx, r, g); err != nil {
		return out, err
	}

	return out, nil
}

func registerGuestChanges(r *registry) {
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_start",
		Description: "Start a guest that is stopped. One already running is left as it is. It answers the task that starts it, and the guest's state once it has.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestChangeIn) (*mcp.CallToolResult, guestChangeOut, error) {
		out, err := changeGuest(ctx, r, in, guestChange{would: "start", done: "started", already: "running", start: func(ctx context.Context, g guestRef) (*string, error) {
			if g.Type == typeContainer {
				res, err := r.pve.PostNodesByNodeLxcByVmidStatusStart(ctx, g.Node, g.VMID, pve.PostNodesByNodeLxcByVmidStatusStartRequest{})

				return res.Answer, err
			}
			res, err := r.pve.PostNodesByNodeQemuByVmidStatusStart(ctx, g.Node, g.VMID, pve.PostNodesByNodeQemuByVmidStatusStartRequest{})

			return res.Answer, err
		}})

		return nil, out, err
	})

	add(r, writeTool, &mcp.Tool{
		Name:        "guest_shutdown",
		Description: "Ask a guest to shut itself down, as pressing its power button does, and wait for it: what it was doing is closed cleanly. A virtual machine needs its guest agent or to heed the button. One already stopped is left as it is; one that will not stop is left running, and guest_stop cuts it off.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestChangeIn) (*mcp.CallToolResult, guestChangeOut, error) {
		out, err := changeGuest(ctx, r, in, guestChange{would: "shut down", done: "shut down", already: "stopped", start: func(ctx context.Context, g guestRef) (*string, error) {
			if g.Type == typeContainer {
				res, err := r.pve.PostNodesByNodeLxcByVmidStatusShutdown(ctx, g.Node, g.VMID, pve.PostNodesByNodeLxcByVmidStatusShutdownRequest{})

				return res.Answer, err
			}
			res, err := r.pve.PostNodesByNodeQemuByVmidStatusShutdown(ctx, g.Node, g.VMID, pve.PostNodesByNodeQemuByVmidStatusShutdownRequest{})

			return res.Answer, err
		}})

		return nil, out, err
	})

	add(r, writeTool, &mcp.Tool{
		Name:        "guest_stop",
		Description: "Stop a guest at once, as pulling its plug does: what it was writing may be lost. guest_shutdown is the clean way, and this is for a guest that will not heed it. One already stopped is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestChangeIn) (*mcp.CallToolResult, guestChangeOut, error) {
		out, err := changeGuest(ctx, r, in, guestChange{would: "stop", done: "stopped", already: "stopped", paused: true, start: func(ctx context.Context, g guestRef) (*string, error) {
			if g.Type == typeContainer {
				res, err := r.pve.PostNodesByNodeLxcByVmidStatusStop(ctx, g.Node, g.VMID, pve.PostNodesByNodeLxcByVmidStatusStopRequest{})

				return res.Answer, err
			}
			res, err := r.pve.PostNodesByNodeQemuByVmidStatusStop(ctx, g.Node, g.VMID, pve.PostNodesByNodeQemuByVmidStatusStopRequest{})

			return res.Answer, err
		}})

		return nil, out, err
	})

	add(r, writeTool, &mcp.Tool{
		Name:        "guest_reboot",
		Description: "Restart a running guest cleanly: it shuts itself down and starts again, with any change to its setup that waits for a restart. A stopped guest is refused: guest_start starts it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestChangeIn) (*mcp.CallToolResult, guestChangeOut, error) {
		out, err := changeGuest(ctx, r, in, guestChange{would: "reboot", done: "rebooted", needs: []string{"running"}, instead: "guest_start starts it", start: func(ctx context.Context, g guestRef) (*string, error) {
			if g.Type == typeContainer {
				res, err := r.pve.PostNodesByNodeLxcByVmidStatusReboot(ctx, g.Node, g.VMID, pve.PostNodesByNodeLxcByVmidStatusRebootRequest{})

				return res.Answer, err
			}
			res, err := r.pve.PostNodesByNodeQemuByVmidStatusReboot(ctx, g.Node, g.VMID, pve.PostNodesByNodeQemuByVmidStatusRebootRequest{})

			return res.Answer, err
		}})

		return nil, out, err
	})
	registerGuestPauses(r)
}

// guestSuspendIn is what pausing a virtual machine, or putting it to disk, takes.
type guestSuspendIn struct {
	guestChangeIn

	ToDisk       bool   `json:"to_disk,omitempty"       jsonschema:"save its memory to disk and stop it, so it uses nothing until resumed, even across a restart of its node; it is only paused unless given"`
	StateStorage string `json:"state_storage,omitempty" jsonschema:"with to_disk, the storage its memory is saved to, which must hold disk images: local-lvm; its own vmstatestorage, or its first disk's storage, unless given"`
}

func registerGuestPauses(r *registry) {
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_suspend",
		Description: "Pause a running virtual machine where it is, keeping its memory, or with to_disk save its memory to disk and stop it. guest_resume carries on from there. One already as asked is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestSuspendIn) (*mcp.CallToolResult, guestChangeOut, error) {
		c := guestChange{would: "pause", done: "paused", already: statePaused, needs: []string{"running"}, instead: "guest_start starts it", machineOnly: true}
		if in.ToDisk {
			c = guestChange{would: "save to disk and stop", done: "hibernated", already: stateHibernated, needs: []string{"running", statePaused}, instead: "guest_start starts it", machineOnly: true, paused: true}
		} else if in.StateStorage != "" {
			return nil, guestChangeOut{}, errors.New("state_storage is where to_disk saves the memory, and is given only with it")
		}
		c.start = func(ctx context.Context, g guestRef) (*string, error) {
			req := pve.PostNodesByNodeQemuByVmidStatusSuspendRequest{Statestorage: in.StateStorage}
			if in.ToDisk {
				req.Todisk = new(client.Flag(true))
			}
			res, err := r.pve.PostNodesByNodeQemuByVmidStatusSuspend(ctx, g.Node, g.VMID, req)

			return res.Answer, err
		}
		out, err := changeGuest(ctx, r, in.guestChangeIn, c)

		return nil, out, err
	})

	add(r, writeTool, &mcp.Tool{
		Name:        "guest_resume",
		Description: "Carry on a virtual machine that is paused, or that guest_suspend saved to disk, from where it was. One already running is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestChangeIn) (*mcp.CallToolResult, guestChangeOut, error) {
		out, err := changeGuest(ctx, r, in, guestChange{would: "resume", done: "resumed", already: "running", needs: []string{statePaused, stateHibernated}, instead: "guest_start starts it", machineOnly: true, paused: true, start: func(ctx context.Context, g guestRef) (*string, error) {
			res, err := r.pve.PostNodesByNodeQemuByVmidStatusResume(ctx, g.Node, g.VMID, pve.PostNodesByNodeQemuByVmidStatusResumeRequest{})

			return res.Answer, err
		}})

		return nil, out, err
	})

	add(r, writeTool, &mcp.Tool{
		Name:        "guest_reset",
		Description: "Restart a running virtual machine at once, as pressing its reset button does: what it was writing may be lost. guest_reboot is the clean way, and this is for a machine that will not heed it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestChangeIn) (*mcp.CallToolResult, guestChangeOut, error) {
		out, err := changeGuest(ctx, r, in, guestChange{would: "reset", done: "reset", needs: []string{"running"}, instead: "guest_start starts it", machineOnly: true, start: func(ctx context.Context, g guestRef) (*string, error) {
			res, err := r.pve.PostNodesByNodeQemuByVmidStatusReset(ctx, g.Node, g.VMID, pve.PostNodesByNodeQemuByVmidStatusResetRequest{})

			return res.Answer, err
		}})

		return nil, out, err
	})
}

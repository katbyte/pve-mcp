package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// guestRow is what a list says of a guest: where it runs, whether it is up, and how much it uses.
type guestRow struct {
	VMID          int64    `json:"vmid"               jsonschema:"the guest's id, unique across the cluster"`
	Name          string   `json:"name"               jsonschema:"the guest's name"`
	Type          string   `json:"type"               jsonschema:"qemu for a virtual machine, lxc for a container"`
	Node          string   `json:"node"               jsonschema:"the node it is on"`
	Status        string   `json:"status"             jsonschema:"running, stopped, paused, or unknown when its node does not answer"`
	Template      bool     `json:"template"           jsonschema:"whether it is a template, which is cloned and never run"`
	CPUPercent    float64  `json:"cpu_percent"        jsonschema:"how busy its processors are, in per cent of what it is given"`
	CPUs          float64  `json:"cpus"               jsonschema:"how many processors it is given"`
	MemoryBytes   int64    `json:"memory_bytes"       jsonschema:"how much memory it is given, in bytes"`
	MemoryUsed    int64    `json:"memory_used_bytes"  jsonschema:"how much of it is in use, in bytes"`
	DiskBytes     int64    `json:"disk_bytes"         jsonschema:"how big its root disk is, in bytes"`
	UptimeSeconds int64    `json:"uptime_seconds"     jsonschema:"how long it has been running, in seconds"`
	Tags          []string `json:"tags"               jsonschema:"its tags"`
	Pool          string   `json:"pool,omitempty"     jsonschema:"the resource pool it is in"`
	HAState       string   `json:"ha_state,omitempty" jsonschema:"what high availability is doing with it, when it is managed: started, stopped, error, fence and the like"`
	Lock          string   `json:"lock,omitempty"     jsonschema:"what holds it locked: backup, migrate, snapshot, rollback and the like; a lock left behind stops the guest being changed"`
}

func registerGuestTools(r *registry) {
	type guestListIn struct {
		Node   string `json:"node,omitempty"   jsonschema:"only the guests on this node"`
		Type   string `json:"type,omitempty"   jsonschema:"only qemu (virtual machines) or only lxc (containers)"`
		Status string `json:"status,omitempty" jsonschema:"only guests in this state: running or stopped"`
		Tag    string `json:"tag,omitempty"    jsonschema:"only guests with this tag"`
		Pool   string `json:"pool,omitempty"   jsonschema:"only guests in this resource pool"`
		Name   string `json:"name,omitempty"   jsonschema:"only guests whose name holds this, in any case"`
		mcpregistry.PageIn
	}
	type guestListOut struct {
		Guests []guestRow `json:"guests"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "guest_list",
		Description: "List the cluster's guests, virtual machines and containers together, by id: where each runs, whether it is up, what it is given and uses, its tags and pool, and any lock on it. Filter by node, type, status, tag, pool or part of a name. guest_get describes one in full.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestListIn) (*mcp.CallToolResult, guestListOut, error) {
		if in.Type != "" && in.Type != typeVM && in.Type != typeContainer {
			return nil, guestListOut{}, fmt.Errorf("type %q: want qemu or lxc", in.Type)
		}

		res, err := r.pve.GetClusterResources(ctx, pve.GetClusterResourcesOptions{Type: "vm"})
		if err != nil {
			return nil, guestListOut{}, fmt.Errorf("listing the guests: %w", err)
		}

		rows := []guestRow{}
		for _, g := range res.Answer {
			row := guestRowOf(g)
			if (in.Node != "" && row.Node != in.Node) || (in.Type != "" && row.Type != in.Type) || (in.Status != "" && row.Status != in.Status) ||
				(in.Pool != "" && row.Pool != in.Pool) || (in.Tag != "" && !slices.Contains(row.Tags, in.Tag)) ||
				(in.Name != "" && !strings.Contains(strings.ToLower(row.Name), strings.ToLower(in.Name))) {
				continue
			}
			rows = append(rows, row)
		}
		sortedBy(rows, func(g guestRow) int64 { return g.VMID })

		out := guestListOut{}
		out.Guests, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, nil
	})

	type guestGetIn struct {
		Guest string `json:"guest" jsonschema:"the guest, by id (100) or by name where no other guest has it"`
	}
	type guestGetOut struct {
		guestRow
		OnBoot      bool              `json:"on_boot"               jsonschema:"whether it starts when its node does"`
		Protected   bool              `json:"protected"             jsonschema:"whether it is protected from being removed"`
		OSType      string            `json:"os_type,omitempty"     jsonschema:"the operating system PVE was told it runs: l26 for Linux, win11, or a distribution for a container"`
		Description string            `json:"description,omitempty" jsonschema:"the notes written for it"`
		Agent       bool              `json:"agent"                 jsonschema:"for a virtual machine, whether its guest agent answers, which a clean shutdown and its addresses need"`
		Config      map[string]string `json:"config"                jsonschema:"every setting in its configuration, by PVE's name for it, as PVE writes it: disks as scsi0, virtio0 or rootfs and mp0, network cards as net0"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "guest_get",
		Description: "Describe one guest, virtual machine or container: whether it is up and what it uses, whether it starts with its node and is protected, and every setting in its configuration, disks and network cards included.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestGetIn) (*mcp.CallToolResult, guestGetOut, error) {
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, guestGetOut{}, err
		}

		res, err := r.pve.GetClusterResources(ctx, pve.GetClusterResourcesOptions{Type: "vm"})
		if err != nil {
			return nil, guestGetOut{}, fmt.Errorf("reading guest %d: %w", g.VMID, err)
		}
		out := guestGetOut{}
		for _, row := range res.Answer {
			if row.Vmid == g.VMID {
				out.guestRow = guestRowOf(row)
			}
		}

		config, err := guestConfig(ctx, r.pve, g)
		if err != nil {
			return nil, out, err
		}
		out.Config = config
		out.OnBoot, out.Protected = config["onboot"] == "1", config["protection"] == "1"
		out.OSType, out.Description = config["ostype"], config["description"]

		if g.Type == typeVM && out.Status == "running" {
			current, err := r.pve.GetNodesByNodeQemuByVmidStatusCurrent(ctx, g.Node, g.VMID)
			if err != nil {
				return nil, out, fmt.Errorf("reading the state of guest %d: %w", g.VMID, err)
			}
			out.Agent = bool(current.Agent)
		}

		return nil, out, nil
	})
}

// guestRowOf is a guest as the cluster's list of what it runs gives it.
func guestRowOf(g pve.GetClusterResourcesAnswer) guestRow {
	return guestRow{
		VMID: g.Vmid, Name: g.Name, Type: g.Type, Node: g.Node, Status: g.Status, Template: bool(g.Template),
		CPUPercent: float64(int64(g.Cpu*1000)) / 10, CPUs: g.Maxcpu, MemoryBytes: g.Maxmem, MemoryUsed: g.Mem, DiskBytes: g.Maxdisk,
		UptimeSeconds: g.Uptime, Tags: tags(g.Tags), Pool: g.Pool, HAState: g.Hastate, Lock: g.Lock,
	}
}

// guestConfig is every setting of a guest's configuration as text, by PVE's name for it. It is read whole rather than into the client's record of
// it, so a setting the description leaves out is kept too.
func guestConfig(ctx context.Context, c *pve.Client, g guestRef) (map[string]string, error) {
	var raw map[string]json.RawMessage
	into := client.AnswerInto(ctx, &raw)

	var err error
	if g.Type == typeContainer {
		_, err = c.GetNodesByNodeLxcByVmidConfig(into, g.Node, g.VMID)
	} else {
		_, err = c.GetNodesByNodeQemuByVmidConfig(into, g.Node, g.VMID)
	}
	if err != nil {
		return nil, fmt.Errorf("reading the configuration of guest %d: %w", g.VMID, err)
	}

	out := make(map[string]string, len(raw))
	for name, value := range raw {
		out[name] = text(value)
	}

	return out, nil
}

// text is a JSON value as text: a string as it is, a number or true and false as written, and anything else as its JSON.
func text(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	switch v := strings.TrimSpace(string(raw)); v {
	case "true":
		return "1"
	case "false":
		return "0"
	case "null":
		return ""
	default:
		return v
	}
}

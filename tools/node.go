package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// nodeRow is what a list says of a node: whether it is up and how busy it is.
type nodeRow struct {
	Node          string  `json:"node"                  jsonschema:"the node's name, its host name"`
	Online        bool    `json:"online"                jsonschema:"whether the node answers the rest of the cluster"`
	CPUPercent    float64 `json:"cpu_percent"           jsonschema:"how busy its processors are, in per cent"`
	CPUs          int64   `json:"cpus"                  jsonschema:"how many processor threads it has"`
	MemoryBytes   int64   `json:"memory_bytes"          jsonschema:"how much memory it has, in bytes"`
	MemoryUsed    int64   `json:"memory_used_bytes"     jsonschema:"how much of it is in use, in bytes"`
	MemoryPercent float64 `json:"memory_percent"        jsonschema:"how much of it is in use, in per cent"`
	UptimeSeconds int64   `json:"uptime_seconds"        jsonschema:"how long it has been running, in seconds"`
	Subscription  string  `json:"subscription"          jsonschema:"its support subscription's level: c, b, s or p for community, basic, standard or premium, or none"`
	Fingerprint   string  `json:"fingerprint,omitempty" jsonschema:"the SHA-256 fingerprint of its certificate, which pve-mcp's --fingerprint takes to trust it"`
}

func registerNodeTools(r *registry) {
	type nodeListIn struct {
		mcpregistry.PageIn
	}
	type nodeListOut struct {
		Nodes []nodeRow `json:"nodes"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_list",
		Description: "List the cluster's nodes by name: whether each is up, how busy its processors and memory are, how long it has been running, and its certificate's fingerprint. node_get describes one in full.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeListIn) (*mcp.CallToolResult, nodeListOut, error) {
		res, err := r.pve.GetNodes(ctx)
		if err != nil {
			return nil, nodeListOut{}, fmt.Errorf("listing the nodes: %w", err)
		}

		rows := make([]nodeRow, 0, len(res.Answer))
		for _, n := range res.Answer {
			rows = append(rows, nodeRow{
				Node: n.Node, Online: n.Status == "online", CPUPercent: float64(int64(n.Cpu*1000)) / 10, CPUs: n.Maxcpu,
				MemoryBytes: n.Maxmem, MemoryUsed: n.Mem, MemoryPercent: percent(n.Mem, n.Maxmem), UptimeSeconds: n.Uptime,
				Subscription: subscriptionOf(n.Level), Fingerprint: n.SslFingerprint,
			})
		}
		sortedBy(rows, func(n nodeRow) string { return n.Node })

		out := nodeListOut{}
		out.Nodes, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, nil
	})

	type nodeGetIn struct {
		Node string `json:"node" jsonschema:"the node, by name"`
	}
	type nodeGetOut struct {
		Node           string   `json:"node"                jsonschema:"the node's name"`
		Version        string   `json:"version"             jsonschema:"the Proxmox VE version it runs, e.g. pve-manager/9.3.1"`
		Kernel         string   `json:"kernel"              jsonschema:"the Linux kernel it runs"`
		BootMode       string   `json:"boot_mode,omitempty" jsonschema:"how it started: efi or legacy-bios"`
		SecureBoot     bool     `json:"secure_boot"         jsonschema:"whether it started with Secure Boot"`
		CPUModel       string   `json:"cpu_model"           jsonschema:"its processor's model"`
		Sockets        int64    `json:"sockets"             jsonschema:"how many processors it has"`
		Cores          int64    `json:"cores"               jsonschema:"how many cores across them"`
		CPUs           int64    `json:"cpus"                jsonschema:"how many processor threads"`
		CPUPercent     float64  `json:"cpu_percent"         jsonschema:"how busy they are, in per cent"`
		Load           []string `json:"load"                jsonschema:"the load average over 1, 5 and 15 minutes"`
		MemoryBytes    int64    `json:"memory_bytes"        jsonschema:"how much memory it has, in bytes"`
		MemoryUsed     int64    `json:"memory_used_bytes"   jsonschema:"how much is in use, in bytes"`
		MemoryFree     int64    `json:"memory_free_bytes"   jsonschema:"how much is free for use, in bytes, counting what the kernel would give back"`
		RootBytes      int64    `json:"root_bytes"          jsonschema:"how big its root file system is, in bytes"`
		RootUsed       int64    `json:"root_used_bytes"     jsonschema:"how much of it is used, in bytes"`
		RootPercent    float64  `json:"root_percent"        jsonschema:"how full it is, in per cent"`
		UptimeSeconds  int64    `json:"uptime_seconds"      jsonschema:"how long it has been running, in seconds"`
		IOWaitFraction float64  `json:"io_wait"             jsonschema:"the share of time its processors waited on disks, 0 to 1"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_get",
		Description: "Describe one node: the Proxmox VE version and kernel it runs, its processors and how busy they are, its memory, how full its root file system is, and how long it has been up.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeGetIn) (*mcp.CallToolResult, nodeGetOut, error) {
		node := strings.TrimSpace(in.Node)
		if node == "" {
			return nil, nodeGetOut{}, errors.New("node is required: a node's name, as node_list gives it")
		}

		s, err := r.pve.GetNodesByNodeStatus(ctx, node)
		if err != nil {
			return nil, nodeGetOut{}, fmt.Errorf("describing node %s: %w", node, err)
		}

		out := nodeGetOut{Node: node, Version: s.Pveversion, CPUPercent: float64(int64(s.Cpu*1000)) / 10, Load: s.Loadavg, UptimeSeconds: s.Uptime}
		if out.Load == nil {
			out.Load = []string{}
		}
		if k := s.CurrentKernel; k != nil {
			out.Kernel = strings.TrimSpace(k.Release + " " + k.Version)
		}
		if b := s.BootInfo; b != nil {
			out.BootMode, out.SecureBoot = b.Mode, bool(b.Secureboot)
		}
		if c := s.Cpuinfo; c != nil {
			out.CPUModel, out.Sockets, out.Cores, out.CPUs = c.Model, c.Sockets, c.Cores, c.Cpus
		}
		if m := s.Memory; m != nil {
			out.MemoryBytes, out.MemoryUsed, out.MemoryFree = m.Total, m.Used, m.Available
		}
		if fs := s.Rootfs; fs != nil {
			out.RootBytes, out.RootUsed, out.RootPercent = fs.Total, fs.Used, percent(fs.Used, fs.Total)
		}

		return nil, out, nil
	})
}

// subscriptionOf is a node's subscription level as PVE writes it, or none.
func subscriptionOf(level string) string {
	if level == "" {
		return "none"
	}

	return level
}

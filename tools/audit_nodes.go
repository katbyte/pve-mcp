package tools

import (
	"cmp"
	"context"
	"fmt"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The limits audit_nodes holds a node to unless told others, in per cent.
const (
	defaultRootPercent   = 90
	defaultMemoryPercent = 95
)

// nodeAudit looks at the cluster and its nodes: one that is down, a cluster that has lost quorum, a root file system or memory nearly full, and
// what nodeHealth finds.
type nodeAudit struct {
	rootPercent   int
	memoryPercent int
}

func (a nodeAudit) run(ctx context.Context, r *registry) (*findings, error) {
	rootPercent, memoryPercent := float64(cmp.Or(a.rootPercent, defaultRootPercent)), float64(cmp.Or(a.memoryPercent, defaultMemoryPercent))

	status, err := r.pve.GetClusterStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading how the cluster is: %w", err)
	}
	nodes, err := r.pve.GetNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the nodes: %w", err)
	}

	f := &findings{}
	clustered := false
	for _, s := range status.Answer {
		clustered = clustered || s.Type == "cluster"
		if s.Type == "cluster" && !s.Quorate {
			f.add(critical, "not_quorate", "cluster", s.Name, "", fmt.Sprintf("cluster %s has lost quorum: too few of its %d nodes are up for it to agree, so no guest can be started, stopped or changed until more are back", s.Name, s.Nodes))
		}
	}

	for _, n := range nodes.Answer {
		f.checked++
		if n.Status != "online" {
			f.add(critical, "node_offline", "node", n.Node, n.Node, fmt.Sprintf("node %s does not answer the rest of the cluster (%s): its guests are not running unless high availability moved them", n.Node, cmp.Or(n.Status, "unknown")))

			continue
		}

		s, err := r.pve.GetNodesByNodeStatus(ctx, n.Node)
		if err != nil {
			return nil, fmt.Errorf("describing node %s: %w", n.Node, err)
		}
		if fs := s.Rootfs; fs != nil && percent(fs.Used, fs.Total) >= rootPercent {
			f.add(warning, "root_full", "node", n.Node, n.Node, fmt.Sprintf("node %s's root file system is %.1f%% full: when it fills, the node can no longer write its logs or its guests' setup", n.Node, percent(fs.Used, fs.Total)))
		}
		if m := s.Memory; m != nil && m.Total > 0 && percent(m.Total-m.Available, m.Total) >= memoryPercent {
			f.add(warning, "memory_full", "node", n.Node, n.Node, fmt.Sprintf("node %s has %.1f%% of its memory in use: a guest may be stopped by the kernel to free some", n.Node, percent(m.Total-m.Available, m.Total)))
		}
		if err := nodeHealth(ctx, r, f, n.Node, clustered); err != nil {
			return nil, err
		}
	}

	return f, nil
}

func registerNodeAudit(r *registry) {
	type nodeAuditIn struct {
		RootPercent   int `json:"root_percent,omitempty"   jsonschema:"how full a node's root file system may be, in per cent, before it is reported; 90 unless given"`
		MemoryPercent int `json:"memory_percent,omitempty" jsonschema:"how much of a node's memory may be in use, in per cent, before it is reported; 95 unless given"`
		mcpregistry.PageIn
	}
	add(r, readTool, &mcp.Tool{
		Name:        "audit_nodes",
		Description: "Find what is wrong with the cluster and its nodes: a cluster that has lost quorum, a node that is down, a root file system or memory nearly full, a certificate near its end, one of PVE's services stopped, a disk failing or worn out, a ZFS pool not well, and updates waiting.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeAuditIn) (*mcp.CallToolResult, auditOut, error) {
		f, err := nodeAudit{rootPercent: in.RootPercent, memoryPercent: in.MemoryPercent}.run(ctx, r)
		if err != nil {
			return nil, auditOut{}, err
		}

		return nil, f.answer(in.PageIn), nil
	})
}

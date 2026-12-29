package tools

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/katbyte/go-kt/version"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// seeAll are the privileges on / a token needs for every read tool to see the whole cluster: its nodes, its guests and its storage.
var seeAll = []string{"Sys.Audit", "VM.Audit", "Datastore.Audit"}

func registerServerTools(r *registry) {
	// serverInfoOut names this binary's build beside the PVE's version, because an MCP client keeps the binary it started with, and that is the one
	// that goes stale unnoticed.
	type serverInfoOut struct {
		PVEMCPVersion string   `json:"pve_mcp_version"   jsonschema:"the build of this MCP server answering, e.g. v0.1.0+4@g8909c7c: the tag, the commits since it, and the commit"`
		Address       string   `json:"address"           jsonschema:"the address the PVE is asked at"`
		Version       string   `json:"version"           jsonschema:"the Proxmox VE version the node asked runs, e.g. 9.3.1"`
		Release       string   `json:"release"           jsonschema:"the release it belongs to, e.g. 9.3"`
		Cluster       string   `json:"cluster,omitempty" jsonschema:"the cluster's name; none for a node on its own"`
		Quorate       bool     `json:"quorate"           jsonschema:"whether enough nodes are up for the cluster to change anything; a node on its own always is"`
		Nodes         int      `json:"nodes"             jsonschema:"how many nodes there are"`
		NodesOnline   int      `json:"nodes_online"      jsonschema:"how many of them answer"`
		Privileges    []string `json:"privileges"        jsonschema:"what the API token may do across the whole cluster (on /), e.g. Sys.Audit, VM.Audit, Datastore.Audit; what it may do on one guest or storage alone is not listed"`
		Note          string   `json:"note,omitempty"    jsonschema:"what a caller should know before going further, when there is something"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "server_info",
		Description: "Check the PVE answers and say what it is: its version, the cluster and how many of its nodes are up, and what the API token may do across the cluster. Also names this MCP server's own build. A PVE that cannot be reached, or that refuses the token, is an error that says which. Start here.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, serverInfoOut, error) {
		out := serverInfoOut{PVEMCPVersion: version.Version, Address: r.pve.Client.BaseURL, Privileges: []string{}}

		v, err := r.pve.GetVersion(ctx)
		if err != nil {
			return nil, out, fmt.Errorf("the PVE at %s could not be asked its version: %w", out.Address, err)
		}
		out.Version, out.Release = v.Version, v.Release

		privileges, err := privilegesAt(ctx, r.pve, "/")
		if err != nil {
			return nil, out, fmt.Errorf("the PVE at %s answers, and would not say what the API token may do: %w", out.Address, err)
		}
		out.Privileges = privileges

		// the cluster's state needs Sys.Audit, so a token without it is told what it cannot see rather than refused
		missing := []string{}
		for _, p := range seeAll {
			if !slices.Contains(privileges, p) {
				missing = append(missing, p)
			}
		}

		if !slices.Contains(missing, "Sys.Audit") {
			status, err := r.pve.GetClusterStatus(ctx)
			if err != nil {
				return nil, out, fmt.Errorf("the PVE at %s answers, and would not say how its cluster is: %w", out.Address, err)
			}
			out.Quorate = true
			for _, s := range status.Answer {
				switch s.Type {
				case "cluster":
					out.Cluster, out.Quorate = s.Name, bool(s.Quorate)
				case "node":
					out.Nodes++
					if s.Online {
						out.NodesOnline++
					}
				}
			}
		}

		switch {
		case len(missing) > 0:
			out.Note = "the API token lacks " + strings.Join(missing, ", ") + " on /, so the tools see only the part of the cluster it was given, and a node, guest or storage it may not see is left out without a word"
		case !out.Quorate:
			out.Note = "the cluster is not quorate: too few of its nodes are up, and nothing can be started, stopped or changed until more are"
		case out.NodesOnline < out.Nodes:
			out.Note = fmt.Sprintf("%d of the cluster's %d nodes do not answer: node_list says which", out.Nodes-out.NodesOnline, out.Nodes)
		}

		return nil, out, nil
	})
}

// privilegesAt is what the API token may do at a path, sorted. PVE answers a map of paths to the privileges held there, each set to 1.
func privilegesAt(ctx context.Context, c *pve.Client, path string) ([]string, error) {
	res, err := c.GetAccessPermissions(ctx, pve.GetAccessPermissionsOptions{Path: path})
	if err != nil {
		return nil, err
	}

	out := []string{}
	for name, held := range res.Answer[path] {
		if held != 0 {
			out = append(out, name)
		}
	}
	slices.Sort(out)

	return out, nil
}

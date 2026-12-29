package tools

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// defaultStoragePercent is how full audit_storage lets a storage be before it reports it, unless told otherwise.
const defaultStoragePercent = 85

// storageAudit looks at the storages each node uses: one it cannot reach, and one nearly full.
type storageAudit struct {
	percent int
}

func (a storageAudit) run(ctx context.Context, r *registry) (*findings, error) {
	limit := float64(cmp.Or(a.percent, defaultStoragePercent))

	rows, err := storageRows(ctx, r)
	if err != nil {
		return nil, err
	}

	f := &findings{}
	for _, s := range rows {
		if !s.Enabled {
			continue
		}
		holdsGuests := slices.Contains(s.Content, "images") || slices.Contains(s.Content, "rootdir")

		for _, u := range s.Usage {
			f.checked++
			switch {
			case !u.Active && holdsGuests:
				f.add(critical, "storage_unreachable", "storage", s.Storage, u.Node, fmt.Sprintf("node %s cannot reach storage %s, which holds guests' disks: a guest on it there cannot start", u.Node, s.Storage))
			case !u.Active:
				f.add(warning, "storage_unreachable", "storage", s.Storage, u.Node, fmt.Sprintf("node %s cannot reach storage %s, which holds %s: what is kept there cannot be used from it", u.Node, s.Storage, joined(s.Content)))
			case u.Percent >= 95:
				f.add(critical, "storage_full", "storage", s.Storage, u.Node, fmt.Sprintf("storage %s is %.1f%% full on node %s: when it fills, a guest writing to it stops and a backup to it fails", s.Storage, u.Percent, u.Node))
			case u.Percent >= limit:
				f.add(warning, "storage_full", "storage", s.Storage, u.Node, fmt.Sprintf("storage %s is %.1f%% full on node %s", s.Storage, u.Percent, u.Node))
			}
			// a shared storage is the same from every node, and one report of it is enough
			if s.Shared && u.Active {
				break
			}
		}
	}

	return f, nil
}

// joined is names as a sentence lists them.
func joined(names []string) string {
	switch len(names) {
	case 0:
		return "nothing"
	case 1:
		return names[0]
	default:
		out := names[0]
		var outSb67 strings.Builder
		for _, n := range names[1 : len(names)-1] {
			outSb67.WriteString(", " + n)
		}
		out += outSb67.String()

		return out + " and " + names[len(names)-1]
	}
}

func registerStorageAudit(r *registry) {
	type storageAuditIn struct {
		Percent int `json:"percent,omitempty" jsonschema:"how full a storage may be, in per cent, before it is reported; 85 unless given, and one 95% full is always critical"`
		mcpregistry.PageIn
	}
	add(r, readTool, &mcp.Tool{
		Name:        "audit_storage",
		Description: "Find storage in trouble: one a node cannot reach, and one nearly full, on each node that uses it. A disabled storage is left out.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in storageAuditIn) (*mcp.CallToolResult, auditOut, error) {
		f, err := storageAudit{percent: in.Percent}.run(ctx, r)
		if err != nil {
			return nil, auditOut{}, err
		}

		return nil, f.answer(in.PageIn), nil
	})
}

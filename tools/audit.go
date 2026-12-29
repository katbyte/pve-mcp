package tools

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Severities of what an audit finds, the gravest first: critical is a guest down or its data at risk, warning what will become that if left, notice
// what is worth knowing and harms nothing yet.
const (
	critical = "critical"
	warning  = "warning"
	notice   = "notice"
)

var severities = []string{critical, warning, notice}

// auditFinding is one thing an audit found wrong.
type auditFinding struct {
	Audit    string `json:"audit,omitempty" jsonschema:"the audit that found it, in audit_all's answer"`
	Severity string `json:"severity"        jsonschema:"critical: a guest is down or its data at risk; warning: it will be if left; notice: worth knowing, harming nothing yet"`
	Check    string `json:"check"           jsonschema:"what was found wrong, as one word that by_check counts"`
	Kind     string `json:"kind"            jsonschema:"what it is about: node, guest, storage, backup_job, backup, task, cluster, user, token"`
	Name     string `json:"name"            jsonschema:"which one, as the tool that describes it takes it: a node's name, a guest's id, a storage's name, a job's id, a task's id, a user or token's id"`
	Node     string `json:"node,omitempty"  jsonschema:"the node it is on"`
	Detail   string `json:"detail"          jsonschema:"the same in a sentence, with what it means and what to look at next"`
}

// auditIn is what every audit takes beside its own limits: how many findings to list, and from where.
type auditIn struct {
	mcpregistry.PageIn
}

// auditOut is what every audit answers: what it found, the gravest first, counted by check, and how much it looked at.
type auditOut struct {
	Findings []auditFinding `json:"findings"`
	ByCheck  map[string]int `json:"by_check" jsonschema:"how many findings there are of each check, on this page or not"`
	Checked  int            `json:"checked"  jsonschema:"how many things the audit looked at: no findings beside nothing checked says there was nothing to look at, not that all is well"`
	mcpregistry.PageOut
}

// findings collects what an audit finds, and answers it paged.
type findings struct {
	all     []auditFinding
	checked int
}

func (f *findings) add(severity, check, kind, name, node, detail string) {
	f.all = append(f.all, auditFinding{Severity: severity, Check: check, Kind: kind, Name: name, Node: node, Detail: detail})
}

// answer is what was found, the gravest first and then by what it is about, one page of it, counted by check.
func (f *findings) answer(in mcpregistry.PageIn) auditOut {
	slices.SortStableFunc(f.all, func(a, b auditFinding) int {
		return cmp.Or(cmp.Compare(slices.Index(severities, a.Severity), slices.Index(severities, b.Severity)), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Check, b.Check))
	})

	out := auditOut{ByCheck: map[string]int{}, Checked: f.checked, Findings: f.all}
	for _, found := range f.all {
		out.ByCheck[found.Check]++
	}
	out.Findings, out.PageOut = mcpregistry.Page(f.all, in)

	return out
}

// audits are every audit, by name, each as audit_all runs it: with what it takes left as nothing, so each holds the cluster to its usual limits.
func audits(now time.Time) []struct {
	name string
	run  func(context.Context, *registry) (*findings, error)
} {
	return []struct {
		name string
		run  func(context.Context, *registry) (*findings, error)
	}{
		{"audit_nodes", nodeAudit{}.run},
		{"audit_storage", storageAudit{}.run},
		{"audit_backups", backupAudit{now: now}.run},
		{"audit_guests", guestAudit{now: now}.run},
		{"audit_tasks", taskAudit{now: now}.run},
		{"audit_access", accessAudit{now: now}.run},
	}
}

func registerAudits(r *registry) {
	registerNodeAudit(r)
	registerStorageAudit(r)
	registerBackupAudit(r)
	registerGuestAudit(r)
	registerTaskAudit(r)
	registerAccessAudit(r)

	type auditCount struct {
		Audit    string `json:"audit"`
		Critical int    `json:"critical"`
		Warning  int    `json:"warning"`
		Notice   int    `json:"notice"`
		Checked  int    `json:"checked"  jsonschema:"how many things it looked at"`
	}
	type auditAllOut struct {
		Audits   []auditCount `json:"audits"   jsonschema:"each audit, with how many findings of each severity it has: run the audit for its own limits"`
		Critical int          `json:"critical" jsonschema:"how many critical findings there are in all"`
		Warning  int          `json:"warning"  jsonschema:"how many warnings there are in all"`
		Notice   int          `json:"notice"   jsonschema:"how many notices there are in all"`
		auditOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "audit_all",
		Description: "Run every audit at its usual limits and say what is wrong with the cluster, the gravest first: nodes down, disks failing, storage full or out of reach, guests with no recent backup, guests left locked, tasks that failed, users and tokens near their end. Each finding names the audit that found it, and each audit is counted by severity. Start here, then run an audit for its own limits.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in auditIn) (*mcp.CallToolResult, auditAllOut, error) {
		all := &findings{}
		out := auditAllOut{}
		for _, audit := range audits(time.Now()) {
			found, err := audit.run(ctx, r)
			if err != nil {
				return nil, auditAllOut{}, fmt.Errorf("%s: %w", audit.name, err)
			}

			count := auditCount{Audit: audit.name, Checked: found.checked}
			for _, f := range found.all {
				f.Audit = audit.name
				all.all = append(all.all, f)
				switch f.Severity {
				case critical:
					count.Critical++
				case warning:
					count.Warning++
				default:
					count.Notice++
				}
			}
			all.checked += found.checked
			out.Critical, out.Warning, out.Notice = out.Critical+count.Critical, out.Warning+count.Warning, out.Notice+count.Notice
			out.Audits = append(out.Audits, count)
		}
		out.auditOut = all.answer(in.PageIn)

		return nil, out, nil
	})
}

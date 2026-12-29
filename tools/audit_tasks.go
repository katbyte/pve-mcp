package tools

import (
	"cmp"
	"context"
	"fmt"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The window audit_tasks looks at, and how long a task may run before it reports it, unless told otherwise.
const (
	defaultTaskHours    = 24
	defaultRunningHours = 12
)

// taskAudit looks at what the nodes have done lately: a task that failed, a backup above all, and one that has run far longer than tasks do.
type taskAudit struct {
	hours        int
	runningHours int
	now          time.Time
}

func (a taskAudit) run(ctx context.Context, r *registry) (*findings, error) {
	hours, running := cmp.Or(a.hours, defaultTaskHours), cmp.Or(a.runningHours, defaultRunningHours)

	tasks, missed, err := tasksOf(ctx, r, taskQuery{Since: a.now.Add(-time.Duration(hours) * time.Hour)})
	if err != nil {
		return nil, err
	}

	f := &findings{}
	for _, node := range missed {
		f.add(warning, "tasks_unread", "node", node, node, "PVE could not reach it just then, so its tasks were not checked: audit_tasks again checks them once it answers")
	}
	for _, t := range tasks {
		f.checked++
		switch {
		case t.Ended == "" && t.Seconds > int64(running)*3600:
			f.add(warning, "task_long", "task", t.UPID, t.Node, fmt.Sprintf("a %s task started %s by %s has run for %d hours: it may be stuck, holding a lock on what it is about; task_log shows its last lines", t.Type, t.Started, t.User, t.Seconds/3600))
		case t.Ended == "" || t.OK:
		case t.Type == "vzdump":
			f.add(critical, "backup_failed", "task", t.UPID, t.Node, fmt.Sprintf("a backup started %s failed: %s; task_log with tail shows which guests it missed", t.Started, t.Status))
		default:
			f.add(warning, "task_failed", "task", t.UPID, t.Node, fmt.Sprintf("a %s task started %s by %s failed: %s", t.Type, t.Started, t.User, t.Status))
		}
	}

	return f, nil
}

func registerTaskAudit(r *registry) {
	type taskAuditIn struct {
		Hours        int `json:"hours,omitempty"         jsonschema:"how far back to look, in hours; 24 unless given"`
		RunningHours int `json:"running_hours,omitempty" jsonschema:"how long a task may run, in hours, before it is reported; 12 unless given"`
		mcpregistry.PageIn
	}
	add(r, readTool, &mcp.Tool{
		Name:        "audit_tasks",
		Description: "Find what went wrong on the nodes lately: a backup that failed, any other task that failed, and a task that has run far longer than tasks do. The last 24 hours unless told otherwise.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in taskAuditIn) (*mcp.CallToolResult, auditOut, error) {
		f, err := taskAudit{hours: in.Hours, runningHours: in.RunningHours, now: time.Now()}.run(ctx, r)
		if err != nil {
			return nil, auditOut{}, err
		}

		return nil, f.answer(in.PageIn), nil
	})
}

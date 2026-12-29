package tools

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// defaultBackupHours is how old a guest's newest backup may be before audit_backups reports it, unless told otherwise: a day's job, and a day's grace.
const defaultBackupHours = 48

// backupAudit looks at whether every guest is backed up: one no job takes, one whose newest backup is old or missing, a backup that failed its check,
// and a job that cannot run.
type backupAudit struct {
	hours int
	now   time.Time
}

func (a backupAudit) run(ctx context.Context, r *registry) (*findings, error) {
	hours := cmp.Or(a.hours, defaultBackupHours)

	guests, err := guestRows(ctx, r)
	if err != nil {
		return nil, err
	}
	jobs, err := backupJobs(ctx, r)
	if err != nil {
		return nil, err
	}
	storages, err := storageRows(ctx, r)
	if err != nil {
		return nil, err
	}
	// a node PVE cannot reach is what audit_nodes and audit_storage report
	backups, _, err := backupsOf(ctx, r, 0)
	if err != nil {
		return nil, err
	}

	f := &findings{}
	for _, j := range jobs {
		f.checked++
		if !j.Enabled {
			f.add(notice, "job_disabled", "backup_job", j.ID, j.Node, fmt.Sprintf("backup job %s is disabled, so the guests only it takes are not backed up", j.ID))

			continue
		}

		at := slices.IndexFunc(storages, func(s storageRow) bool { return s.Storage == j.Storage })
		switch {
		case at < 0:
			f.add(critical, "job_storage_missing", "backup_job", j.ID, j.Node, fmt.Sprintf("backup job %s puts its backups on storage %s, which the cluster does not have: every run fails", j.ID, j.Storage))
		case !storages[at].Enabled:
			f.add(critical, "job_storage_disabled", "backup_job", j.ID, j.Node, fmt.Sprintf("backup job %s puts its backups on storage %s, which is disabled: every run fails", j.ID, j.Storage))
		case !slices.Contains(storages[at].Content, "backup"):
			f.add(critical, "job_storage_no_backups", "backup_job", j.ID, j.Node, fmt.Sprintf("backup job %s puts its backups on storage %s, which is not set to hold backups: every run fails", j.ID, j.Storage))
		}
	}

	newest := map[string]backupRow{}
	for _, b := range backups {
		if b.Verified == "failed" {
			f.add(critical, "backup_verify_failed", "backup", b.VolID, b.Node, fmt.Sprintf("the backup of guest %s taken %s on %s failed its last check on the Proxmox Backup Server: it may not restore", b.BackupID, b.BackupTime, b.Storage))
		}
		if _, seen := newest[b.BackupID]; !seen {
			newest[b.BackupID] = b
		}
	}

	limit := time.Duration(hours) * time.Hour
	for _, g := range guests {
		if g.Template {
			continue
		}
		f.checked++
		id := strconv.FormatInt(g.VMID, 10)
		taken := slices.ContainsFunc(jobs, func(j jobRow) bool { return j.Enabled && j.covers(g) })
		b, has := newest[id]

		switch {
		case !taken && !has:
			f.add(critical, "guest_never_backed_up", "guest", id, g.Node, fmt.Sprintf("guest %d (%s) has no backup on any storage, and no enabled backup job takes it", g.VMID, g.Name))
		case !taken:
			f.add(warning, "guest_not_in_job", "guest", id, g.Node, fmt.Sprintf("no enabled backup job takes guest %d (%s): its newest backup, taken %s, is one taken by hand", g.VMID, g.Name, b.BackupTime))
		case !has:
			f.add(critical, "guest_no_backup", "guest", id, g.Node, fmt.Sprintf("a backup job takes guest %d (%s), and it has no backup on any storage: task_list with type vzdump and failed says why", g.VMID, g.Name))
		case a.now.Sub(time.Unix(b.backupStamp, 0)) > limit:
			f.add(warning, "backup_old", "guest", id, g.Node, fmt.Sprintf("guest %d (%s)'s newest backup was taken %s, more than %d hours ago: its job may be failing", g.VMID, g.Name, b.BackupTime, hours))
		}
	}

	return f, nil
}

func registerBackupAudit(r *registry) {
	type backupAuditIn struct {
		Hours int `json:"hours,omitempty" jsonschema:"how old a guest's newest backup may be, in hours, before it is reported; 48 unless given"`
		mcpregistry.PageIn
	}
	add(r, readTool, &mcp.Tool{
		Name:        "audit_backups",
		Description: "Find guests that are not safely backed up: one no enabled job takes, one with no backup, one whose newest backup is old, a backup that failed its check on a Proxmox Backup Server, and a job whose storage is missing or cannot hold backups. Templates are left out.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in backupAuditIn) (*mcp.CallToolResult, auditOut, error) {
		f, err := backupAudit{hours: in.Hours, now: time.Now()}.run(ctx, r)
		if err != nil {
			return nil, auditOut{}, err
		}

		return nil, f.answer(in.PageIn), nil
	})
}

package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/katbyte/pandorest/client"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// jobRow is a backup job: when it runs, which guests it takes and where it puts them.
type jobRow struct {
	ID        string  `json:"id"                 jsonschema:"the job's id, which backup_job_get takes"`
	Enabled   bool    `json:"enabled"            jsonschema:"whether it runs on its schedule"`
	Schedule  string  `json:"schedule"           jsonschema:"when it runs, in PVE's calendar form: sat 02:00, daily, mon..fri 21:30"`
	NextRun   string  `json:"next_run,omitempty" jsonschema:"when it runs next; none when it is disabled"`
	Storage   string  `json:"storage"            jsonschema:"the storage the backups go to, which storage_list describes"`
	Selection string  `json:"selection"          jsonschema:"which guests it takes: all, the guests of a pool, or the guests it names"`
	VMIDs     []int64 `json:"vmids"              jsonschema:"the guests it names, when it names them"`
	Exclude   []int64 `json:"exclude"            jsonschema:"the guests it leaves out, when it takes all"`
	Pool      string  `json:"pool,omitempty"     jsonschema:"the pool whose guests it takes"`
	Node      string  `json:"node,omitempty"     jsonschema:"the only node whose guests it takes; every node when empty"`
	Mode      string  `json:"mode"               jsonschema:"how a running guest is backed up: snapshot while it runs, suspend for a moment, or stop it"`
	Compress  string  `json:"compress,omitempty" jsonschema:"how a backup in a file is compressed: zstd, lzo, gzip, or 0 for not at all"`
	Keep      string  `json:"keep,omitempty"     jsonschema:"which backups the job keeps once it has run, e.g. keep-last=3,keep-daily=7; the storage's own setting when empty"`
	Protected bool    `json:"protected"          jsonschema:"whether each backup it takes is kept from being pruned or removed"`
	Comment   string  `json:"comment,omitempty"  jsonschema:"what the job is for, as written"`
}

// numbers are guests' ids written joined by commas, sorted, and empty rather than null.
func numbers(s string) []int64 {
	out := []int64{}
	for _, part := range list(s) {
		if n, err := strconv.ParseInt(part, 10, 64); err == nil {
			out = append(out, n)
		}
	}
	slices.Sort(out)

	return out
}

// keepOf is a job's rule for which backups to keep, as PVE writes one in the storage's setup.
func keepOf(k *pve.GetClusterBackupAnswerPruneBackups) string {
	if k == nil {
		return ""
	}
	if k.KeepAll {
		return "keep-all=1"
	}

	parts := []string{}
	for _, p := range []struct {
		name string
		n    client.Integer
	}{{"keep-last", k.KeepLast}, {"keep-hourly", k.KeepHourly}, {"keep-daily", k.KeepDaily}, {"keep-weekly", k.KeepWeekly}, {"keep-monthly", k.KeepMonthly}, {"keep-yearly", k.KeepYearly}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", p.name, p.n))
		}
	}

	return strings.Join(parts, ",")
}

// jobRowOf is a backup job as the cluster's list of them gives it.
func jobRowOf(j pve.GetClusterBackupAnswer) jobRow {
	row := jobRow{
		ID: j.Id, Enabled: bool(j.Enabled), Schedule: j.Schedule, NextRun: when(j.NextRun), Storage: j.Storage, VMIDs: numbers(j.Vmid), Exclude: numbers(j.Exclude),
		Pool: j.Pool, Node: j.Node, Mode: cmp.Or(j.Mode, "snapshot"), Compress: j.Compress, Keep: keepOf(j.PruneBackups), Protected: bool(j.Protected), Comment: j.Comment,
	}
	switch {
	case bool(j.All):
		row.Selection = "all"
	case j.Pool != "":
		row.Selection = "pool"
	default:
		row.Selection = "named"
	}

	return row
}

// covers is whether a job takes a guest when it runs.
func (j jobRow) covers(g guestRow) bool {
	if j.Node != "" && j.Node != g.Node {
		return false
	}

	switch j.Selection {
	case "all":
		return !slices.Contains(j.Exclude, g.VMID)
	case "pool":
		return g.Pool == j.Pool
	default:
		return slices.Contains(j.VMIDs, g.VMID)
	}
}

// backupJobs are the cluster's backup jobs, by id.
func backupJobs(ctx context.Context, r *registry) ([]jobRow, error) {
	res, err := r.pve.GetClusterBackup(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the backup jobs: %w", err)
	}

	rows := make([]jobRow, 0, len(res.Answer))
	for _, j := range res.Answer {
		rows = append(rows, jobRowOf(j))
	}
	sortedBy(rows, func(j jobRow) string { return j.ID })

	return rows, nil
}

// guestRows are every guest in the cluster, by id.
func guestRows(ctx context.Context, r *registry) ([]guestRow, error) {
	res, err := r.pve.GetClusterResources(ctx, pve.GetClusterResourcesOptions{Type: "vm"})
	if err != nil {
		return nil, fmt.Errorf("listing the guests: %w", err)
	}

	rows := make([]guestRow, 0, len(res.Answer))
	for _, g := range res.Answer {
		rows = append(rows, guestRowOf(g))
	}
	sortedBy(rows, func(g guestRow) int64 { return g.VMID })

	return rows, nil
}

// backupsOf are the backups of the cluster's guests, or of one when vmid is given, on every storage that holds backups, newest first, with the
// nodes PVE could not reach just then, whose backups are left out.
func backupsOf(ctx context.Context, r *registry, vmid int64) ([]backupRow, []string, error) {
	storages, err := storageRows(ctx, r)
	if err != nil {
		return nil, nil, err
	}

	now := time.Now()
	rows, missed := []backupRow{}, []string{}
	for _, s := range storages {
		if !s.Enabled || !slices.Contains(s.Content, "backup") {
			continue
		}
		nodes, err := nodesReaching(ctx, r, s, "")
		switch {
		case err != nil && len(s.Usage) == 0:
			// one just added that no node has reported on yet is looked in all the same
			if nodes, err = unreportedNodes(ctx, r, s); err != nil {
				return nil, nil, err
			}
		case err != nil:
			// a storage no node can reach is what audit_storage reports; its backups cannot be listed until one can
			continue
		}

		opts := pve.GetNodesByNodeStorageByStorageContentOptions{Content: "backup"}
		if vmid > 0 {
			opts.Vmid = &vmid
		}
		for _, node := range nodes {
			each := client.EachItem(ctx, func(item pve.GetNodesByNodeStorageByStorageContentAnswer) error {
				if vmid == 0 || item.Vmid == vmid {
					rows = append(rows, backupOf(s, node, item, now))
				}

				return nil
			})
			if _, err := r.pve.GetNodesByNodeStorageByStorageContent(each, node, s.Storage, opts); err != nil {
				if !unreached(err) {
					return nil, nil, fmt.Errorf("listing the backups on %s from node %s: %w", s.Storage, node, err)
				}
				if !slices.Contains(missed, node) {
					missed = append(missed, node)
				}
			}
		}
	}
	slices.SortStableFunc(rows, func(a, b backupRow) int {
		return cmp.Or(cmp.Compare(b.backupStamp, a.backupStamp), strings.Compare(a.VolID, b.VolID))
	})

	return rows, missed, nil
}

func registerBackupTools(r *registry) {
	type jobListIn struct {
		mcpregistry.PageIn
	}
	type jobListOut struct {
		Jobs []jobRow `json:"jobs"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "backup_job_list",
		Description: "List the cluster's backup jobs: when each runs and runs next, which guests it takes, the storage it puts them on, and which backups it keeps. guest_backups says which jobs take one guest, and what backups it has.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in jobListIn) (*mcp.CallToolResult, jobListOut, error) {
		rows, err := backupJobs(ctx, r)
		if err != nil {
			return nil, jobListOut{}, err
		}

		out := jobListOut{}
		out.Jobs, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, nil
	})

	type jobGetIn struct {
		ID string `json:"id" jsonschema:"the job's id, as backup_job_list gives it"`
	}
	type jobDisk struct {
		Disk     string `json:"disk"             jsonschema:"the guest's setting that holds it: scsi0, rootfs, mp0 and the like"`
		Volume   string `json:"volume,omitempty" jsonschema:"the volume it is on"`
		Included bool   `json:"included"         jsonschema:"whether the job backs it up"`
		Reason   string `json:"reason,omitempty" jsonschema:"why it is or is not: backup=0 on the disk leaves it out"`
	}
	type jobGuest struct {
		VMID  int64     `json:"vmid"`
		Name  string    `json:"name"`
		Type  string    `json:"type"`
		Node  string    `json:"node"`
		Disks []jobDisk `json:"disks" jsonschema:"each of its disks, and whether the job backs it up"`
	}
	type jobGetOut struct {
		jobRow
		Guests []jobGuest `json:"guests" jsonschema:"the guests it takes as the cluster stands now"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "backup_job_get",
		Description: "Describe one backup job and name the guests it takes as the cluster stands now: all of them less those left out, a pool's, or the ones it names. Each guest's disks are listed with whether the job backs them up.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in jobGetIn) (*mcp.CallToolResult, jobGetOut, error) {
		id := strings.TrimSpace(in.ID)
		if id == "" {
			return nil, jobGetOut{}, errors.New("id is required: a backup job's id, as backup_job_list gives it")
		}

		jobs, err := backupJobs(ctx, r)
		if err != nil {
			return nil, jobGetOut{}, err
		}
		at := slices.IndexFunc(jobs, func(j jobRow) bool { return j.ID == id })
		if at < 0 {
			ids := make([]string, 0, len(jobs))
			for _, j := range jobs {
				ids = append(ids, j.ID)
			}

			return nil, jobGetOut{}, fmt.Errorf("there is no backup job %q: there are %s", id, cmp.Or(strings.Join(ids, ", "), "none"))
		}
		guests, err := guestRows(ctx, r)
		if err != nil {
			return nil, jobGetOut{}, err
		}

		volumes, err := r.pve.GetClusterBackupByIdIncludedVolumes(ctx, id)
		if err != nil {
			return nil, jobGetOut{}, fmt.Errorf("reading the disks backup job %s takes: %w", id, err)
		}
		disks := map[int64][]jobDisk{}
		if volumes.Answer != nil {
			for _, g := range volumes.Answer.Children {
				for _, d := range g.Children {
					// PVE puts the guest's id in front: 101:rootfs
					_, disk, _ := strings.Cut(d.Id, ":")
					disks[g.Id] = append(disks[g.Id], jobDisk{Disk: cmp.Or(disk, d.Id), Volume: d.Name, Included: bool(d.Included), Reason: d.Reason})
				}
			}
		}

		job := jobs[at]
		out := jobGetOut{jobRow: job, Guests: []jobGuest{}}
		for _, g := range guests {
			if job.covers(g) {
				row := jobGuest{VMID: g.VMID, Name: g.Name, Type: g.Type, Node: g.Node, Disks: disks[g.VMID]}
				if row.Disks == nil {
					row.Disks = []jobDisk{}
				}
				out.Guests = append(out.Guests, row)
			}
		}

		return nil, out, nil
	})

	type guestBackupsIn struct {
		Guest string `json:"guest" jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		mcpregistry.PageIn
	}
	type guestBackupsOut struct {
		VMID       int64       `json:"vmid"             jsonschema:"the guest's id"`
		Name       string      `json:"name"             jsonschema:"the guest's name"`
		BackupType string      `json:"backup_type"      jsonschema:"vm or ct, as Proxmox Backup Server names it"`
		BackupID   string      `json:"backup_id"        jsonschema:"the guest's id as Proxmox Backup Server names it"`
		Jobs       []jobRow    `json:"jobs"             jsonschema:"the backup jobs that take it, enabled or not"`
		Newest     string      `json:"newest,omitempty" jsonschema:"when its newest backup was taken, on any storage"`
		Backups    []backupRow `json:"backups"          jsonschema:"its backups on every storage that holds backups, newest first"`
		Note       string      `json:"note,omitempty"   jsonschema:"what is wrong, when something is: no job takes it, or it has no backup"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "guest_backups",
		Description: "Say how one guest is backed up: the jobs that take it and its backups on every storage, newest first, each named as Proxmox Backup Server names it (backup_type, backup_id, backup_time, datastore, namespace), so a pbs MCP server can be asked whether a backup landed and was checked.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestBackupsIn) (*mcp.CallToolResult, guestBackupsOut, error) {
		ref, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, guestBackupsOut{}, err
		}
		guests, err := guestRows(ctx, r)
		if err != nil {
			return nil, guestBackupsOut{}, err
		}
		jobs, err := backupJobs(ctx, r)
		if err != nil {
			return nil, guestBackupsOut{}, err
		}
		backups, missed, err := backupsOf(ctx, r, ref.VMID)
		if err != nil {
			return nil, guestBackupsOut{}, err
		}

		out := guestBackupsOut{VMID: ref.VMID, Name: ref.Name, BackupType: backupTypeOf(ref.Type), BackupID: strconv.FormatInt(ref.VMID, 10), Jobs: []jobRow{}}
		for _, g := range guests {
			if g.VMID != ref.VMID {
				continue
			}
			for _, j := range jobs {
				if j.covers(g) {
					out.Jobs = append(out.Jobs, j)
				}
			}
		}
		if len(backups) > 0 {
			out.Newest = backups[0].BackupTime
		}

		switch {
		case !slices.ContainsFunc(out.Jobs, func(j jobRow) bool { return j.Enabled }) && len(backups) == 0:
			out.Note = "no enabled backup job takes this guest, and it has no backup on any storage the cluster uses"
		case !slices.ContainsFunc(out.Jobs, func(j jobRow) bool { return j.Enabled }):
			out.Note = "no enabled backup job takes this guest: its backups are only those taken by hand"
		case len(backups) == 0:
			out.Note = "a backup job takes this guest, and it has no backup on any storage the cluster uses: task_list with type vzdump and failed says whether a run failed"
		}
		if len(missed) > 0 {
			out.Note = strings.TrimPrefix(out.Note+"; ", "; ") + fmt.Sprintf("PVE could not reach %s just then, so its backups there are left out", strings.Join(missed, " or "))
		}
		out.Backups, out.PageOut = mcpregistry.Page(backups, in.PageIn)

		return nil, out, nil
	})

	type backupRunIn struct {
		Guest     string `json:"guest"               jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		Storage   string `json:"storage"             jsonschema:"the storage to put the backup on, one that holds backups"`
		Mode      string `json:"mode,omitempty"      jsonschema:"how to back up a running guest: snapshot (the default) while it runs, suspend it for a moment, or stop it"`
		Notes     string `json:"notes,omitempty"     jsonschema:"notes to keep with the backup"`
		Protected bool   `json:"protected,omitempty" jsonschema:"keep the backup from being pruned or removed"`
		Wait      int    `json:"wait,omitempty"      jsonschema:"seconds to wait for it to finish, at most 600; 0 returns once it has started"`
		DryRun    bool   `json:"dry_run,omitempty"   jsonschema:"say what would be backed up where, and back up nothing"`
	}
	type backupRunOut struct {
		changed
		Task *taskRow `json:"task,omitempty" jsonschema:"the backup's task, which task_get and task_log follow"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "backup_run",
		Description: "Back up one guest now, to a storage that holds backups, as a job would. It answers the task, which task_get and task_log follow; with wait it waits for the backup to finish. It only adds: older backups are left for the storage's jobs to prune.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in backupRunIn) (*mcp.CallToolResult, backupRunOut, error) {
		out := backupRunOut{Changes: []string{}, DryRun: in.DryRun}
		mode := cmp.Or(in.Mode, "snapshot")
		if !slices.Contains([]string{"snapshot", "suspend", "stop"}, mode) {
			return nil, out, fmt.Errorf("mode %q: want snapshot, suspend or stop", in.Mode)
		}
		ref, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		s, err := findStorage(ctx, r, strings.TrimSpace(in.Storage))
		if err != nil {
			return nil, out, err
		}
		if !slices.Contains(s.Content, "backup") {
			return nil, out, fmt.Errorf("storage %s does not hold backups, it holds %s: storage_list with content backup names those that do", s.Storage, strings.Join(s.Content, ", "))
		}
		if in.DryRun {
			out.did("would back up %s to %s, in %s mode", "", ref.named(), s.Storage, mode)

			return nil, out, nil
		}

		// PVE prunes by the storage's keep rules after a backup unless told not to, which would make a backup asked for remove others
		req := pve.PostNodesByNodeVzdumpRequest{Vmid: strconv.FormatInt(ref.VMID, 10), Storage: s.Storage, Mode: mode, NotesTemplate: in.Notes, Remove: new(client.Flag(false))}
		if in.Protected {
			req.Protected = new(client.Flag(true))
		}
		res, err := r.pve.PostNodesByNodeVzdump(ctx, ref.Node, req)
		if err != nil {
			return nil, out, fmt.Errorf("backing up guest %s to %s: %w", ref.named(), s.Storage, err)
		}
		if res.Answer == nil || *res.Answer == "" {
			return nil, out, fmt.Errorf("backing up guest %s to %s: the PVE did not say which task it started", ref.named(), s.Storage)
		}
		out.did("", "began backing up %s to %s, in %s mode", ref.named(), s.Storage, mode)

		row, err := waitForTask(ctx, r, *res.Answer, mcpregistry.WaitFor(min(in.Wait, 600), 0))
		out.Task = &row
		if err == nil && row.Status == "running" {
			out.noted("the backup was still running when the wait was over: task_get follows it")
		}

		return nil, out, err
	})
}

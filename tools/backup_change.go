package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/katbyte/pandorest/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Making, changing and removing backup jobs.

// jobConfig is every setting of a backup job as text, by PVE's name for it, read whole so a setting the description leaves out is kept too.
func jobConfig(ctx context.Context, r *registry, id string) (map[string]string, error) {
	var raw map[string]json.RawMessage
	if _, err := r.pve.GetClusterBackupById(client.AnswerInto(ctx, &raw), id); err != nil {
		return nil, fmt.Errorf("reading the backup job %s: %w", id, err)
	}

	out := make(map[string]string, len(raw))
	for name, value := range raw {
		out[name] = text(value)
	}

	return out, nil
}

// findJob is a backup job by id; one there is none of is refused, naming those there are.
func findJob(ctx context.Context, r *registry, id string) (jobRow, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return jobRow{}, errors.New("id is required: a backup job's id, as backup_job_list gives it")
	}
	jobs, err := backupJobs(ctx, r)
	if err != nil {
		return jobRow{}, err
	}
	if at := slices.IndexFunc(jobs, func(j jobRow) bool { return j.ID == id }); at >= 0 {
		return jobs[at], nil
	}

	ids := make([]string, 0, len(jobs))
	for _, j := range jobs {
		ids = append(ids, j.ID)
	}

	return jobRow{}, missing{fmt.Errorf("there is no backup job %q: there are %s", id, cmp.Or(strings.Join(ids, ", "), "none"))}
}

// jobIn is what a backup job is made or changed with, by its own arguments.
type jobIn struct {
	Schedule      string            `json:"schedule,omitempty"       jsonschema:"when it runs, in PVE's calendar form: daily, sat 02:00, mon..fri 21:30, *-*-1 03:00"`
	Storage       string            `json:"storage,omitempty"        jsonschema:"the storage its backups go to, which must hold backups"`
	All           *bool             `json:"all,omitempty"            jsonschema:"take every guest, less those in exclude"`
	Guests        []string          `json:"guests,omitempty"         jsonschema:"take only these guests, by id or name"`
	Pool          string            `json:"pool,omitempty"           jsonschema:"take the guests of this resource pool"`
	Exclude       []string          `json:"exclude,omitempty"        jsonschema:"with all, the guests to leave out, by id or name"`
	Node          *string           `json:"node,omitempty"           jsonschema:"take only the guests on this node; empty for every node"`
	Mode          string            `json:"mode,omitempty"           jsonschema:"how a running guest is backed up: snapshot while it runs, suspend for a moment, or stop it"`
	Compress      string            `json:"compress,omitempty"       jsonschema:"for a storage that keeps files, how to compress them: zstd, lzo, gzip, or 0 for not at all"`
	Keep          *string           `json:"keep,omitempty"           jsonschema:"which backups to keep once it has run, as keep-last=3,keep-daily=7; empty to keep as the storage says"`
	Enabled       *bool             `json:"enabled,omitempty"        jsonschema:"whether it runs on its schedule"`
	Protected     *bool             `json:"protected,omitempty"      jsonschema:"keep each backup it takes from being pruned or removed"`
	Comment       *string           `json:"comment,omitempty"        jsonschema:"what it is for"`
	NotesTemplate *string           `json:"notes_template,omitempty" jsonschema:"the notes each backup is given, where {{guestname}}, {{vmid}}, {{node}} and {{cluster}} are filled in"`
	Settings      map[string]string `json:"settings,omitempty"       jsonschema:"any other settings by PVE's own names: {\"mailto\": \"ops@example.net\", \"bwlimit\": \"51200\"}"`
}

// settings are what the job is to be given by PVE's names, with the settings to take away beside them: a guest list taken away when every guest is
// asked for, and so on. A guest or storage that is not there is refused here, where PVE would take it.
func (in jobIn) settings(ctx context.Context, r *registry) (set map[string]string, drop []string, err error) {
	given := map[string]string{}
	if in.Schedule != "" {
		given["schedule"] = strings.TrimSpace(in.Schedule)
	}
	if in.Storage != "" {
		s, findErr := findStorage(ctx, r, in.Storage)
		if findErr != nil {
			return nil, nil, findErr
		}
		if !slices.Contains(s.Content, "backup") {
			return nil, nil, fmt.Errorf("storage %s does not hold backups, it holds %s: give one that does", s.Storage, strings.Join(s.Content, ", "))
		}
		given["storage"] = s.Storage
	}

	asked := 0
	for _, a := range []bool{in.All != nil && *in.All, len(in.Guests) > 0, in.Pool != ""} {
		if a {
			asked++
		}
	}
	switch {
	case asked > 1:
		return nil, nil, errors.New("give one of all, guests and pool: a job takes every guest, the guests it names, or a pool's")
	case in.All != nil && *in.All:
		given["all"], drop = "1", []string{"vmid", "pool"}
	case len(in.Guests) > 0:
		ids, _, idErr := guestIDs(ctx, r, in.Guests)
		if idErr != nil {
			return nil, nil, idErr
		}
		given["vmid"], drop = ids, []string{"all", "pool", "exclude"}
	case in.Pool != "":
		if _, err := findPool(ctx, r, in.Pool); err != nil {
			return nil, nil, err
		}
		given["pool"], drop = in.Pool, []string{"all", "vmid", "exclude"}
	}
	if len(in.Exclude) > 0 {
		if len(in.Guests) > 0 || in.Pool != "" {
			return nil, nil, errors.New("exclude goes with all: a job that names its guests, or takes a pool's, leaves out by not naming them")
		}
		ids, _, idErr := guestIDs(ctx, r, in.Exclude)
		if idErr != nil {
			return nil, nil, idErr
		}
		given["exclude"] = ids
	}

	for name, s := range map[string]*string{"node": in.Node, "prune-backups": in.Keep, "comment": in.Comment, "notes-template": in.NotesTemplate} {
		if s == nil {
			continue
		}
		if v := strings.TrimSpace(*s); v != "" {
			given[name] = v
		} else {
			drop = append(drop, name)
		}
	}
	for name, b := range map[string]*bool{"enabled": in.Enabled, "protected": in.Protected} {
		if b != nil {
			given[name] = map[bool]string{true: "1", false: "0"}[*b]
		}
	}
	if in.Mode != "" {
		if !slices.Contains([]string{"snapshot", "suspend", "stop"}, in.Mode) {
			return nil, nil, fmt.Errorf("mode %q: want snapshot, suspend or stop", in.Mode)
		}
		given["mode"] = in.Mode
	}
	if in.Compress != "" {
		given["compress"] = in.Compress
	}

	set, err = merged(in.Settings, given)

	return set, drop, err
}

func registerBackupJobChanges(r *registry) {
	type jobCreateIn struct {
		ID string `json:"id,omitempty" jsonschema:"the job's id: letters, digits, dashes; PVE makes one unless given"`
		jobIn
		DryRun bool `json:"dry_run,omitempty" jsonschema:"say what would be made and make nothing"`
	}
	type jobChangeOut struct {
		changed
		Job *jobRow `json:"job,omitempty" jsonschema:"the job as it is now; none on a dry run"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "backup_job_create",
		Description: "Make a backup job: when it runs, which guests it takes (all of them less some, those it names, or a pool's), the storage it backs them up to, and which backups it keeps. A job with the id asked for already there is left as it is; backup_job_update changes one.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in jobCreateIn) (*mcp.CallToolResult, jobChangeOut, error) {
		out := jobChangeOut{Changes: []string{}, DryRun: in.DryRun}
		switch {
		case strings.TrimSpace(in.Schedule) == "":
			return nil, out, errors.New("schedule is required: when the job runs, as daily or sat 02:00")
		case in.Storage == "":
			return nil, out, errors.New("storage is required: the storage its backups go to")
		case (in.All == nil || !*in.All) && len(in.Guests) == 0 && in.Pool == "":
			return nil, out, errors.New("give all, guests or pool: which guests the job takes")
		}
		if in.ID != "" {
			switch have, err := findJob(ctx, r, in.ID); {
			case err == nil:
				out.Job = &have
				out.noted("nothing needed doing: the backup job %s is already there, and backup_job_update changes it", have.ID)

				return nil, out, nil
			case !isMissing(err):
				return nil, out, err
			}
		}
		settings, _, err := in.settings(ctx, r)
		if err != nil {
			return nil, out, err
		}
		if in.ID != "" {
			settings["id"] = strings.TrimSpace(in.ID)
		}
		if in.DryRun {
			out.did("would make a backup job with %s", "", settingsSaid(settings))

			return nil, out, nil
		}

		before, err := backupJobs(ctx, r)
		if err != nil {
			return nil, out, err
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/backup", settings, nil); err != nil {
			return nil, out, fmt.Errorf("making the backup job: %w", err)
		}
		after, err := backupJobs(ctx, r)
		if err != nil {
			return nil, out, err
		}
		for _, j := range after {
			if !slices.ContainsFunc(before, func(b jobRow) bool { return b.ID == j.ID }) {
				out.Job = &j
			}
		}
		id := settings["id"]
		if out.Job != nil {
			id = out.Job.ID
		}
		out.did("", "made the backup job %s, with %s", id, settingsSaid(settings))

		return nil, out, nil
	})

	type jobUpdateIn struct {
		ID string `json:"id" jsonschema:"the job's id, as backup_job_list gives it"`
		jobIn
		Remove []string `json:"remove,omitempty"  jsonschema:"other settings to take away, by PVE's names"`
		DryRun bool     `json:"dry_run,omitempty" jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "backup_job_update",
		Description: "Change a backup job: its schedule, storage, which guests it takes, how, which backups it keeps, and whether it runs. Each change is said with what it was. Settings already as asked are left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in jobUpdateIn) (*mcp.CallToolResult, jobChangeOut, error) {
		out := jobChangeOut{Changes: []string{}, DryRun: in.DryRun}
		job, err := findJob(ctx, r, in.ID)
		if err != nil {
			return nil, out, err
		}
		settings, drop, err := in.settings(ctx, r)
		if err != nil {
			return nil, out, err
		}
		now, err := jobConfig(ctx, r, job.ID)
		if err != nil {
			return nil, out, err
		}

		// a job that does not take every guest is left so, rather than all taken away
		remove := slices.DeleteFunc(append(drop, in.Remove...), func(k string) bool { return k == "all" && now["all"] == "0" })
		send, err := out.changesTo(now, settings, remove)
		if err != nil {
			return nil, out, err
		}
		if len(send) == 0 {
			out.Job = &job
			out.noted("nothing needed doing: the backup job %s is already as asked", job.ID)

			return nil, out, nil
		}
		if in.DryRun {
			return nil, out, nil
		}

		if err := settingsCall(ctx, r.pve, http.MethodPut, "/cluster/backup/"+url.PathEscape(job.ID), send, nil); err != nil {
			return nil, out, fmt.Errorf("changing the backup job %s: %w", job.ID, err)
		}
		job, err = findJob(ctx, r, job.ID)
		out.Job = &job

		return nil, out, err
	})

	type jobDeleteIn struct {
		ID      string `json:"id"                jsonschema:"the job's id, as backup_job_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and nothing is removed"`
	}
	type jobDeleteOut struct {
		ID string `json:"id" jsonschema:"the job removed"`
		removal
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "backup_job_delete",
		Description: "Remove a backup job, so the guests it took are no longer backed up by it. The backups it made stay where they are. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in jobDeleteIn) (*mcp.CallToolResult, jobDeleteOut, error) {
		job, err := findJob(ctx, r, in.ID)
		out := jobDeleteOut{ID: job.ID}
		if err != nil {
			return nil, out, err
		}

		takes := map[string]string{"all": "every guest", "pool": "the guests of the pool " + job.Pool}[job.Selection]
		if takes == "" {
			ids := make([]string, 0, len(job.VMIDs))
			for _, id := range job.VMIDs {
				ids = append(ids, strconv.FormatInt(id, 10))
			}
			takes = "the guests " + strings.Join(ids, ", ")
		}
		out.goes("the backup job %s, which backs up %s to %s at %s", job.ID, takes, job.Storage, job.Schedule)
		out.Note = "the backups it made stay on their storage"
		if !in.Confirm {
			out.Note = sentences(out.Note, "nothing was removed: confirm removes it")

			return nil, out, nil
		}
		if _, err := r.pve.DeleteClusterBackupById(ctx, job.ID); err != nil {
			return nil, out, fmt.Errorf("removing the backup job %s: %w", job.ID, err)
		}
		out.done()

		return nil, out, nil
	})
}

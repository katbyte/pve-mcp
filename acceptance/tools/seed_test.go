//go:build acceptance

package tools_test

import (
	"fmt"
	"os"
	"strings"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// seed makes what the tests read through the tools, as the SDK's suite makes it with the SDK: the pool, the guests, a container template, the
// backup jobs and a backup of web. Each step is one a person would take, and a step already done says so and changes nothing, so a PVE seeded
// before is seeded again in place.
func seed() error {
	if _, err := call("pool_create", map[string]any{"pool": layout.Pool, "comment": "guests a weekly job backs up"}); err != nil {
		return err
	}

	// no hardware help: a PVE running emulated has none to give
	machine := map[string]string{"kvm": "0", "ostype": "l26"}
	if _, err := call("guest_create", map[string]any{"type": "qemu", "name": layout.WebName, "vmid": layout.WebVM, "node": layout.Node, "memory_mb": 64, "cores": 1, "tags": []string{layout.Tag}, "description": "made by pve-mcp's test environment", "settings": machine, "start": true}); err != nil {
		return err
	}
	if _, err := call("guest_create", map[string]any{"type": "qemu", "name": layout.Template, "vmid": layout.TemplateVM, "node": layout.Node, "memory_mb": 64, "cores": 1, "description": "made by pve-mcp's test environment", "settings": machine}); err != nil {
		return err
	}
	if _, err := call("guest_template_convert", map[string]any{"guest": layout.Template}); err != nil {
		return err
	}
	// started as it was made, and again here for a PVE seeded before where it has since stopped
	if _, err := call("guest_start", map[string]any{"guest": layout.WebName, "wait": 300}); err != nil {
		return err
	}

	fetched, err := call("template_download", map[string]any{"template": layout.DBTemplate, "storage": layout.TemplateFolder, "node": layout.Node, "wait": 600})
	if err != nil {
		return err
	}
	if _, err := call("guest_create", map[string]any{"type": "lxc", "name": layout.DBName, "vmid": layout.DB, "node": layout.Node, "template": fetched["volid"], "disk": layout.DBRootStorage + ":1", "memory_mb": 64, "cores": 1, "pool": layout.Pool, "on_boot": true, "description": "made by pve-mcp's test environment", "wait": 300}); err != nil {
		return err
	}

	for _, job := range []map[string]any{
		{"id": layout.Nightly, "schedule": layout.NightlySchedule, "storage": layout.BackupStorage, "all": true, "mode": "snapshot", "compress": "zstd", "keep": layout.BackupKeep, "enabled": true, "comment": "every guest, every night"},
		{"id": layout.PoolJob, "schedule": layout.PoolSchedule, "storage": layout.BackupStorage, "pool": layout.Pool, "mode": "stop", "compress": "zstd", "enabled": false, "comment": "the lab's guests, weekly"},
	} {
		if _, err := call("backup_job_create", job); err != nil {
			return err
		}
	}

	return backedUp()
}

// backedUp backs web up to the folder storage, unless a backup of it is there.
func backedUp() error {
	have, err := call("guest_backups", map[string]any{"guest": layout.WebName})
	if err != nil {
		return err
	}
	if backups, ok := have["backups"].([]any); ok && len(backups) > 0 {
		return nil
	}

	ran, err := call("backup_run", map[string]any{"guest": layout.WebName, "storage": layout.BackupStorage, "notes": "{{guestname}}, by the test environment", "wait": 600})
	if err != nil {
		return err
	}
	if task, ok := ran["task"].(map[string]any); !ok || !acctest.BoolOf(task["ok"]) {
		return fmt.Errorf("backing up %s: %v", layout.WebName, ran)
	}

	return nil
}

// call is one step of the seeding, said as it is taken: the run's log shows how far it got.
func call(tool string, args map[string]any) (map[string]any, error) {
	got, err := suite.Invoke(tool, args)
	if err != nil {
		return nil, fmt.Errorf("seeding with %s: %w", tool, err)
	}

	said := []string{}
	if changes, ok := got["changes"].([]any); ok {
		for _, c := range changes {
			said = append(said, acctest.Str(c))
		}
	}
	if note := acctest.Str(got["note"]); note != "" {
		said = append(said, note)
	}
	fmt.Fprintf(os.Stderr, "seeding with %s: %s\n", tool, strings.Join(said, "; "))

	return got, nil
}

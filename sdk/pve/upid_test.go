package pve_test

import (
	"strings"
	"testing"
	"time"

	"github.com/katbyte/pve-mcp/sdk/pve"
)

// A task's id is read into its parts and written back as PVE wrote it; one from a Proxmox Backup Server, or not an id at all, is refused saying so.
func TestATasksIDIsReadIntoItsParts(t *testing.T) {
	t.Parallel()

	const id = "UPID:pve1:000009B3:000062D1:6B2B0513:vzdump:101:mcp@pve!read:"
	u, err := pve.ParseUPID(id)
	if err != nil {
		t.Fatal(err)
	}
	if u.Node != "pve1" || u.PID != 0x9B3 || u.PStart != 0x62D1 || u.Type != "vzdump" || u.ID != "101" || u.User != "mcp@pve!read" || !u.Started.Equal(time.Unix(0x6B2B0513, 0)) {
		t.Errorf("%s reads as %+v", id, u)
	}
	if u.String() != id {
		t.Errorf("%+v writes as %s, want %s", u, u, id)
	}

	for given, says := range map[string]string{
		"UPID:pbs1:000009B3:000062D1:00000001:6B2B0513:backup:store1:mcp@pbs!read:": "is not a PVE task id",
		"UPID:pve1:nothex:000062D1:6B2B0513:vzdump:101:root@pam:":                   "not a hexadecimal number",
		"UPID::000009B3:000062D1:6B2B0513:vzdump:101:root@pam:":                     "names no node",
		"vzdump 101": "is not a PVE task id",
	} {
		if _, err := pve.ParseUPID(given); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("ParseUPID(%q) = %v, want it refused saying %q", given, err, says)
		}
	}
}

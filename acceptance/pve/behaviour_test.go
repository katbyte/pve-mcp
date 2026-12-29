//go:build acceptance

package pve_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/katbyte/pve-mcp/acceptance/layout"
	"github.com/katbyte/pve-mcp/sdk/pve"
)

// PVE refuses true and false for a yes or a no in an address, and takes 1 and 0: why the client is generated with Flags, which sends 1 and 0 there.
//
//nolint:paralleltest // see reads_test.go
func TestAYesInAnAddressIsOneNotTrue(t *testing.T) {
	if status, body := raw(t, http.MethodGet, "/access/users?full=true"); status != http.StatusBadRequest || !strings.Contains(string(body), "type check") {
		t.Errorf("full=true = %d %s, want it refused as PVE refused it", status, body)
	}
	if status, body := raw(t, http.MethodGet, "/access/users?full=1"); status != http.StatusOK {
		t.Errorf("full=1 = %d %s", status, body)
	}
}

// A value PVE will not take is refused with why, by the value's name, and the client's error carries both: what the tools pass on to a reader.
//
//nolint:paralleltest // see reads_test.go
func TestARefusalSaysWhyByName(t *testing.T) {
	_, err := live.c.PostNodesByNodeQemuByVmidSnapshot(t.Context(), layout.Node, layout.WebVM, pve.PostNodesByNodeQemuByVmidSnapshotRequest{Snapname: "1 not a name"})
	if err == nil || !strings.Contains(err.Error(), "snapname:") || !strings.Contains(err.Error(), "400") {
		t.Errorf("a snapshot named as PVE will not take = %v, want the 400 and why, by name", err)
	}

	_, err = live.c.GetNodesByNodeQemuByVmidConfig(t.Context(), layout.Node, 999)
	if err == nil || !strings.Contains(err.Error(), "999") {
		t.Errorf("a guest that is not there = %v, want PVE's words naming it", err)
	}
}

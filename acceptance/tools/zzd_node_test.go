//go:build acceptance

package tools_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
	"github.com/katbyte/pve-mcp/acceptance/setup"
)

// pve2 is to be removed from the cluster: refused while it is on, and switched off. One of two nodes off leaves the cluster without quorum, and PVE
// removes no node then, so the answer says the command on pve1 that gives quorum back, which PVE's API cannot do. It runs last, as pve2 cannot come
// back as it was: .scripts/testenv.sh up gives a fresh pair.
//
//nolint:paralleltest // see reads_test.go
func TestANodeIsRemovedOnceItIsOff(t *testing.T) {
	if msg := suite.CallErr(t, "cluster_node_remove", map[string]any{"node": layout.Second, "confirm": true}); !strings.Contains(msg, "pve2 is online: switch it off first") {
		t.Fatalf("removing pve2 while it is on = %q", msg)
	}

	// pve2 is switched off, and the cluster watched until it sees it go
	if off := suite.Call(t, "node_power", map[string]any{"node": layout.Second, "action": "shutdown", "with_guests": true}); !slices.Equal(acctest.Strs(t, off["changes"], "changes"), []string{"shut down pve2"}) {
		t.Fatalf("node_power shutdown = %v", off)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	p := &setup.PVE{Root: root, Node: layout.Node}
	for {
		if _, online, err := p.Member(ctx, layout.Second); err == nil && !online {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("pve2 did not go off: %v", context.Cause(ctx))
		case <-time.After(5 * time.Second):
		}
	}

	// QEMU wakes no machine, so the packet is sent for the MAC address pve2 was given and it stays off
	if woken := suite.Call(t, "node_power", map[string]any{"node": layout.Second, "action": "wake"}); woken["mac"] != pve2MAC {
		t.Errorf("node_power wake = %v, want the packet sent for %s", woken, pve2MAC)
	}

	if c := suite.Call(t, "cluster_get", nil); acctest.BoolOf(c["quorate"]) || !strings.Contains(acctest.Str(c["note"]), "not quorate") {
		t.Errorf("the cluster with pve2 off = %v", c)
	}
	asked := suite.Call(t, "cluster_node_remove", map[string]any{"node": layout.Second})
	if goes := acctest.Strs(t, asked["would_go"], "would_go"); !acctest.IsBool(asked["removed"], false) || len(goes) != 1 || !strings.HasPrefix(goes[0], "pve2 from the cluster lab") || !strings.Contains(acctest.Str(asked["note"]), "`pvecm expected 1`") {
		t.Errorf("without confirm = %v", asked)
	}
	if msg := suite.CallErr(t, "cluster_node_remove", map[string]any{"node": layout.Second, "confirm": true}); !strings.Contains(msg, "not quorate with pve2 off, and PVE removes no node until it is") {
		t.Errorf("removing pve2 without quorum = %q", msg)
	}
}

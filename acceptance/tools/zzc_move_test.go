//go:build acceptance

package tools_test

import (
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// db, a stopped container, is moved to pve2 and back with its disk; web, a running machine, is refused until asked to move while it runs, and is
// moved so and back. Each move answers the node the guest ends on.
//
//nolint:paralleltest // see reads_test.go
func TestGuestsAreMovedToTheOtherNodeAndBack(t *testing.T) {
	for _, g := range []struct {
		name string
		more map[string]any
	}{
		{layout.DBName, nil},
		{layout.WebName, map[string]any{"online": true}},
	} {
		there := map[string]any{"guest": g.name, "node": layout.Second, "wait": 600}
		back := map[string]any{"guest": g.name, "node": layout.Node, "wait": 600}
		for k, v := range g.more {
			there[k], back[k] = v, v
		}

		if g.more != nil {
			if msg := suite.CallErr(t, "guest_migrate", map[string]any{"guest": g.name, "node": layout.Second}); !strings.Contains(msg, "online moves it while it runs") {
				t.Errorf("moving running %s without online = %q", g.name, msg)
			}
		}
		if dry := suite.Call(t, "guest_migrate", with(there, "dry_run", true)); dry["node"] != layout.Node || dry["task"] != nil {
			t.Errorf("a dry run of moving %s = %v", g.name, dry)
		}
		for _, move := range []map[string]any{there, back} {
			got := suite.Call(t, "guest_migrate", move)
			if got["node"] != move["node"] || !acctest.BoolOf(acctest.Object(t, got["task"], "task")["ok"]) {
				t.Fatalf("moving %s to %s = %v", g.name, move["node"], got)
			}
		}
		if again := suite.Call(t, "guest_migrate", back); !strings.Contains(acctest.Str(again["note"]), "already on "+layout.Node) {
			t.Errorf("moving %s to where it is = %v", g.name, again)
		}
	}
}

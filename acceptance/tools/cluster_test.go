//go:build acceptance

package tools_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// The two nodes are made a cluster through the tools, as an operator would: pve1 on its own is said to be, a cluster is made of it as root, and pve2
// is added by its address and fingerprint, each on its address on the link between them. It runs first, so every test after it meets a cluster of
// two. A later run against the same machines finds the cluster made, and checks it as it is.
//
//nolint:paralleltest // see reads_test.go
func TestTheNodesAreMadeACluster(t *testing.T) {
	if before := suite.Call(t, "cluster_get", nil); before["cluster"] == nil {
		if !strings.Contains(acctest.Str(before["note"]), "cluster_create") {
			t.Errorf("pve1 on its own is described as %v", before)
		}

		dry := suite.Call(t, "cluster_create", map[string]any{"name": layout.Cluster, "dry_run": true})
		if !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would make the cluster lab of pve1, at " + layout.Address[layout.Node]}) || dry["task"] != nil {
			t.Errorf("a dry run of making the cluster = %v", dry)
		}
		made := suite.Call(t, "cluster_create", map[string]any{"name": layout.Cluster, "links": []string{layout.Address[layout.Node]}, "wait": 600})
		if made["cluster"] != layout.Cluster || !acctest.BoolOf(acctest.Object(t, made["task"], "task")["ok"]) {
			t.Fatalf("making the cluster = %v", made)
		}
	}
	if again := suite.Call(t, "cluster_create", map[string]any{"name": layout.Cluster}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") {
		t.Errorf("making the cluster again = %v", again)
	}

	c := suite.Call(t, "cluster_get", nil)
	switch n, ok := rowsBy(t, c["nodes"], "name")[layout.Second]; {
	case !ok:
		dry := suite.Call(t, "cluster_join", map[string]any{"address": test.second, "fingerprint": test.secondPrint, "dry_run": true})
		if dry["node"] != layout.Second || !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would add pve2 to the cluster lab, by way of pve1 at " + layout.Address[layout.Node]}) {
			t.Errorf("a dry run of adding pve2 = %v", dry)
		}
		joined := suite.Call(t, "cluster_join", map[string]any{"address": test.second, "fingerprint": test.secondPrint, "links": []string{layout.Address[layout.Second]}, "wait": 600})
		if joined["node"] != layout.Second || !acctest.BoolOf(acctest.Object(t, joined["task"], "task")["ok"]) || !strings.Contains(acctest.Str(joined["note"]), "its fingerprint is") {
			t.Fatalf("adding pve2 = %v", joined)
		}
	case !acctest.BoolOf(n["online"]):
		t.Fatal("pve2 is in the cluster and off, as the last test of an earlier run leaves it: .scripts/testenv.sh up gives a fresh pair")
	}

	after := suite.Call(t, "cluster_get", nil)
	nodes := rowsBy(t, after["nodes"], "name")
	if after["cluster"] != layout.Cluster || !acctest.BoolOf(after["quorate"]) || after["joins_by"] != layout.Node || len(nodes) != 2 {
		t.Fatalf("the cluster = %v", after)
	}
	for _, name := range layout.Nodes {
		if n := nodes[name]; !acctest.BoolOf(n["online"]) || n["address"] != layout.Address[name] || acctest.NumOr0(n["votes"]) != 1 || acctest.Str(n["fingerprint"]) == "" {
			t.Errorf("%s is in the cluster as %v", name, n)
		}
	}
	if corosync := acctest.Object(t, after["corosync"], "corosync"); len(acctest.Strs(t, corosync["links"], "links")) == 0 || corosync["config_version"] == nil || corosync["qdevice"] != nil {
		t.Errorf("how the nodes talk = %v", corosync)
	}

	// pve2 now shows a certificate the cluster signed, and is found in the cluster when asked again by it
	again := suite.Call(t, "cluster_join", map[string]any{"address": test.second, "fingerprint": nodes[layout.Second]["fingerprint"]})
	if !strings.Contains(acctest.Str(again["note"]), "nothing needed doing: pve2 is already in the cluster lab") {
		t.Errorf("adding pve2 again = %v", again)
	}

	// pve1 lists pve2 some seconds before it reaches it, longer on a slow machine, and pve2's API restarts once more soon after it joins: the tests
	// after this read pve2 through pve1, so it is to answer for ten seconds running
	var since time.Time
	steady := acctest.EventuallyWithin(3*time.Minute, func() bool {
		if !secondReached(t) {
			since = time.Time{}

			return false
		}
		if since.IsZero() {
			since = time.Now()
		}

		return time.Since(since) >= 10*time.Second
	})
	if !steady {
		t.Fatalf("pve1 does not reach %s steadily three minutes after it joined", layout.Second)
	}
}

// secondReached is whether pve1 reaches pve2 now: pve2 listed as up and answering for its tasks, each storage active on it, and web's backups found
// with no node left out.
func secondReached(t *testing.T) bool {
	t.Helper()

	if _, err := suite.Invoke("task_list", map[string]any{"node": layout.Second, "hours": 1}); err != nil {
		return false
	}
	nodes, err := suite.Invoke("node_list", nil)
	if err != nil || !acctest.BoolOf(rowsBy(t, nodes["nodes"], "node")[layout.Second]["online"]) {
		return false
	}
	storages, err := suite.Invoke("storage_list", nil)
	if err != nil {
		return false
	}
	for _, s := range acctest.Rows(t, storages["storages"], "storages") {
		if slices.ContainsFunc(acctest.Rows(t, s["usage"], "usage"), func(u map[string]any) bool { return !acctest.BoolOf(u["active"]) }) {
			return false
		}
	}
	backups, err := suite.Invoke("guest_backups", map[string]any{"guest": layout.WebName})

	return err == nil && !strings.Contains(acctest.Str(backups["note"]), "could not reach")
}

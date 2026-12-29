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

// The spare disk each test machine has, empty at the start, and the ZFS pool made on it on both nodes.
const spareDisk, pool = "/dev/vdb", "tank"

// Each node's spare disk is partitioned, wiped and made a ZFS pool the cluster uses; web, given a disk on it, is replicated to the other node, and
// then everything is taken apart, the disks wiped.
//
//nolint:paralleltest // the tests share one PVE
func TestDisksAreMadeAPoolAGuestIsReplicatedTo(t *testing.T) {
	for _, node := range layout.Nodes {
		removeLater(t, "node_disk_storage_delete", map[string]any{"node": node, "kind": "zfs", "name": pool, "wipe_disks": true, "wait": 300, "confirm": true}, "has no zfs storage")
	}
	removeLater(t, "replication_delete", map[string]any{"job": "100-0", "confirm": true}, "there is no replication job")

	for _, node := range layout.Nodes {
		free := acctest.Rows(t, suite.Call(t, "node_disk_list", map[string]any{"node": node, "unused": true})["disks"], "disks")
		if !slices.ContainsFunc(free, func(d map[string]any) bool { return d["disk"] == spareDisk }) {
			t.Fatalf("%s's free disks = %v, want %s", node, free, spareDisk)
		}
	}
	if _, err := suite.Invoke("node_disk_list", map[string]any{"node": layout.Node, "disk": spareDisk}); err != nil {
		t.Logf("a virtual disk's health report: %v", err)
	}

	if got := suite.Call(t, "node_disk_initgpt", map[string]any{"node": layout.Node, "disk": spareDisk}); !acctest.BoolOf(acctest.Object(t, got["disk"], "disk")["gpt"]) {
		t.Errorf("node_disk_initgpt = %v", got)
	}
	if gone := suite.Call(t, "node_disk_wipe", map[string]any{"node": layout.Node, "disk": spareDisk, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("node_disk_wipe = %v", gone)
	}

	for _, node := range layout.Nodes {
		made := suite.Call(t, "node_disk_storage_create", map[string]any{"node": node, "kind": "zfs", "name": pool, "disks": []any{spareDisk}, "wait": 300})
		if s := acctest.Object(t, made["storage"], "storage"); s["health"] != "ONLINE" {
			t.Fatalf("making the pool on %s = %v", node, made)
		}
	}
	if pools := acctest.Rows(t, suite.Call(t, "node_disk_storage_list", map[string]any{"node": layout.Second})["storages"], "storages"); !slices.ContainsFunc(pools, func(s map[string]any) bool { return s["kind"] == "zfs" && s["name"] == pool }) {
		t.Errorf("%s's storage = %v", layout.Second, pools)
	}

	// web has no disk, which replication needs, so it is stopped and given one on the pool, and started once it is gone again
	suite.Call(t, "guest_stop", map[string]any{"guest": layout.WebName, "wait": 300})
	suite.PutBack(t, "guest_start", map[string]any{"guest": layout.WebName, "wait": 300})
	suite.PutBack(t, "guest_config_set", map[string]any{"guest": layout.WebName, "remove": []any{"scsi1", "unused0"}})
	suite.Call(t, "guest_config_set", map[string]any{"guest": layout.WebName, "settings": map[string]any{"scsi1": pool + ":1"}})

	made := suite.Call(t, "replication_create", map[string]any{"guest": layout.WebName, "target": layout.Second, "schedule": "*/30"})
	if job := acctest.Object(t, made["job"], "job"); job["job"] != "100-0" || job["source"] != layout.Node || job["target"] != layout.Second {
		t.Fatalf("replication_create = %v", made)
	}
	if out := suite.Call(t, "replication_update", map[string]any{"job": "100-0", "settings": map[string]any{"rate": "10", "comment": "made by the live tests"}}); acctest.Object(t, out["job"], "job")["rate"] != "10" {
		t.Errorf("replication_update = %v", out)
	}
	ran := suite.Call(t, "replication_run", map[string]any{"job": "100-0", "wait": 300})
	if j := acctest.Object(t, ran["job"], "job"); j["last_sync"] == nil || j["error"] != nil {
		t.Errorf("replication_run = %v", ran)
	}
	if jobs := acctest.Rows(t, suite.Call(t, "replication_list", nil)["jobs"], "jobs"); len(jobs) != 1 {
		t.Errorf("replication_list = %v", jobs)
	}
	if log := acctest.Strs(t, suite.Call(t, "replication_list", map[string]any{"log": "100-0"})["log"], "log"); len(log) == 0 || !strings.Contains(strings.Join(log, "\n"), "100-0") {
		t.Errorf("the replication log = %v", log)
	}

	if gone := suite.Call(t, "replication_delete", map[string]any{"job": "100-0", "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("replication_delete = %v", gone)
	}
	if !acctest.EventuallyWithin(3*time.Minute, func() bool {
		return len(acctest.Rows(t, suite.Call(t, "replication_list", nil)["jobs"], "jobs")) == 0
	}) {
		t.Error("the job is still there three minutes after it was removed, with its copy on the other node")
	}
	suite.Call(t, "guest_config_set", map[string]any{"guest": layout.WebName, "remove": []any{"scsi1"}})
	suite.Call(t, "guest_config_set", map[string]any{"guest": layout.WebName, "remove": []any{"unused0"}})
	suite.Call(t, "guest_start", map[string]any{"guest": layout.WebName, "wait": 300})

	for _, node := range []string{layout.Second, layout.Node} {
		if gone := suite.Call(t, "node_disk_storage_delete", map[string]any{"node": node, "kind": "zfs", "name": pool, "wipe_disks": true, "wait": 300, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
			t.Errorf("taking the pool apart on %s = %v", node, gone)
		}
	}
}

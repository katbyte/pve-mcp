//go:build acceptance

package pve_test

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/katbyte/pve-mcp/acceptance/layout"
	"github.com/katbyte/pve-mcp/acceptance/setup"
	"github.com/katbyte/pve-mcp/sdk/pve"
)

// Every answer the tools read, read into the client's record for it: each must read whole, and say nothing the record leaves out. They are asked one
// at a time, as an emulated PVE drops connections when asked many things at once.
//
//nolint:paralleltest // see above
func TestTheAnswersTheToolsReadFitTheirRecords(t *testing.T) {
	vm := "/nodes/" + layout.Node + "/qemu/100"
	for _, c := range []struct {
		path     string
		record   any
		expected []string
	}{
		{"/version", pve.GetVersionAnswer{}, nil},
		{"/nodes", []pve.GetNodesAnswer{}, nil},
		{"/nodes/" + layout.Node + "/status", pve.GetNodesByNodeStatusAnswer{}, nil},
		{"/cluster/status", []pve.GetClusterStatusAnswer{}, nil},
		{"/cluster/resources?type=vm", []pve.GetClusterResourcesAnswer{}, nil},
		{"/cluster/resources?type=storage", []pve.GetClusterResourcesAnswer{}, nil},
		{"/storage", []pve.GetStorageAnswer{}, nil},
		{"/nodes/" + layout.Node + "/storage", []pve.GetNodesByNodeStorageAnswer{}, nil},
		{"/nodes/" + layout.Node + "/storage/" + layout.BackupStorage + "/content", []pve.GetNodesByNodeStorageByStorageContentAnswer{}, nil},
		{"/cluster/backup", []pve.GetClusterBackupAnswer{}, nil},
		{"/cluster/backup-info/not-backed-up", []pve.GetClusterBackupInfoNotBackedUpAnswer{}, nil},
		{vm + "/status/current", pve.GetNodesByNodeQemuByVmidStatusCurrentAnswer{}, nil},
		{vm + "/snapshot", []pve.GetNodesByNodeQemuByVmidSnapshotAnswer{}, nil},
		{vm + "/config", pve.GetNodesByNodeQemuByVmidConfigAnswer{}, nil},
		{"/nodes/" + layout.Node + "/tasks?source=all", []pve.GetNodesByNodeTasksAnswer{}, nil},
		{"/pools", []pve.GetPoolsAnswer{}, nil},
		{"/access/users?full=1", []pve.GetAccessUsersAnswer{}, nil},
		{"/cluster/ha/status/current", []pve.GetClusterHaStatusCurrentAnswer{}, nil},
		{"/cluster/sdn/vnets", []pve.GetClusterSdnVnetsAnswer{}, nil},
		{"/cluster/resources?type=sdn", []pve.GetClusterResourcesAnswer{}, nil},
		{"/access/acl", []pve.GetAccessAclAnswer{}, nil},
		{"/access/groups", []pve.GetAccessGroupsAnswer{}, nil},
		{"/access/roles", []pve.GetAccessRolesAnswer{}, nil},
		{"/access/domains", []pve.GetAccessDomainsAnswer{}, nil},
		{"/access/tfa", []pve.GetAccessTfaAnswer{}, nil},
	} {
		t.Run(c.path, func(t *testing.T) {
			fits(t, c.path, c.record, c.expected...)
		})
	}
}

// A running container's answers fit their records too: a container writes its pressure as text, where a virtual machine writes numbers, and only
// while it runs. db is started for the test, unless it runs, and stopped after it.
//
//nolint:paralleltest // see above
func TestARunningContainersAnswersFitTheirRecords(t *testing.T) {
	containerRunning(t)

	ct := "/nodes/" + layout.Node + "/lxc/" + strconv.Itoa(layout.DB)
	for _, c := range []struct {
		path   string
		record any
	}{
		{"/nodes/" + layout.Node + "/lxc", []pve.GetNodesByNodeLxcAnswer{}},
		{ct + "/status/current", pve.GetNodesByNodeLxcByVmidStatusCurrentAnswer{}},
		{ct + "/config", pve.GetNodesByNodeLxcByVmidConfigAnswer{}},
		{ct + "/snapshot", []pve.GetNodesByNodeLxcByVmidSnapshotAnswer{}},
		{ct + "/interfaces", []pve.GetNodesByNodeLxcByVmidInterfacesAnswer{}},
		{"/cluster/backup/" + layout.Nightly, pve.GetClusterBackupByIdAnswer{}},
	} {
		t.Run(c.path, func(t *testing.T) {
			fits(t, c.path, c.record)
		})
	}

	// a running container writes each address's prefix length as text, once its network is up a moment after it starts
	addressed := func(n pve.GetNodesByNodeLxcByVmidInterfacesAnswer) bool { return len(n.IpAddresses) > 0 }
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(2 * time.Second) {
		nics, err := live.c.GetNodesByNodeLxcByVmidInterfaces(t.Context(), layout.Node, layout.DB)
		if err != nil {
			t.Fatal(err)
		}

		i := slices.IndexFunc(nics.Answer, addressed)
		if i >= 0 && nics.Answer[i].IpAddresses[0].Prefix < 1 {
			t.Errorf("an address of the running container reads without its prefix: %+v", nics.Answer[i])
		}
		if i >= 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the running container had no address after a minute: %+v", nics.Answer)
		}
	}
}

// containerRunning starts db for the test, unless it runs, and stops it after.
func containerRunning(t *testing.T) {
	t.Helper()

	p := &setup.PVE{Root: live.c, Node: layout.Node}
	now, err := live.c.GetNodesByNodeLxcByVmidStatusCurrent(t.Context(), layout.Node, layout.DB)
	if err != nil {
		t.Fatal(err)
	}
	if now.Answer.Status != "running" {
		started, err := live.c.PostNodesByNodeLxcByVmidStatusStart(t.Context(), layout.Node, layout.DB, pve.PostNodesByNodeLxcByVmidStatusStartRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Wait(t.Context(), started.Answer); err != nil {
			t.Fatal(err)
		}
	}

	t.Cleanup(func() {
		stopped, err := live.c.PostNodesByNodeLxcByVmidStatusStop(context.Background(), layout.Node, layout.DB, pve.PostNodesByNodeLxcByVmidStatusStopRequest{})
		if err == nil {
			err = p.Wait(context.Background(), stopped.Answer)
		}
		if err != nil {
			t.Errorf("stopping db again: %v", err)
		}
	})
}

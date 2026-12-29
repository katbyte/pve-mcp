//go:build acceptance

package pve_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/acceptance/layout"
	"github.com/katbyte/pve-mcp/acceptance/setup"
	"github.com/katbyte/pve-mcp/sdk/pve"
)

// A guest's numbered settings, net0 and scsi0 and the like, are written and read by number: a machine is made with a network card and a disk, given
// a second card, read back, and has the card taken away by its name. The machine is removed after.
//
//nolint:paralleltest // see reads_test.go
func TestNumberedSettingsAreWrittenAndReadByNumber(t *testing.T) {
	const vmid = 990
	p := &setup.PVE{Root: live.c, Node: layout.Node}
	config := "/nodes/" + layout.Node + "/qemu/" + strconv.Itoa(vmid) + "/config"

	made, err := live.c.PostNodesByNodeQemu(t.Context(), layout.Node, pve.PostNodesByNodeQemuRequest{
		Vmid: vmid, Name: "numbered", Memory: "64", Cores: 1, Kvm: new(client.Flag(false)), Description: "made by pve-mcp's live tests, and removed after",
		NetN: map[int]string{0: "virtio,bridge=vmbr0"}, ScsiN: map[int]string{0: layout.DBRootStorage + ":1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		gone, err := live.c.DeleteNodesByNodeQemuByVmid(context.Background(), layout.Node, vmid, pve.DeleteNodesByNodeQemuByVmidOptions{Purge: new(true), DestroyUnreferencedDisks: new(true)})
		if err == nil {
			err = p.Wait(context.Background(), gone.Answer)
		}
		if err != nil {
			t.Errorf("removing %d: %v", vmid, err)
		}
	})
	if err := p.Wait(t.Context(), made.Answer); err != nil {
		t.Fatal(err)
	}

	if _, err := live.c.PutNodesByNodeQemuByVmidConfig(t.Context(), layout.Node, vmid, pve.PutNodesByNodeQemuByVmidConfigRequest{NetN: map[int]string{1: "e1000,bridge=vmbr0,link_down=1"}}); err != nil {
		t.Fatal(err)
	}
	cfg := guestConfig(t, vmid)
	if len(cfg.NetN) != 2 || !strings.HasPrefix(cfg.NetN[0], "virtio=") || !strings.Contains(cfg.NetN[0], "bridge=vmbr0") || !strings.HasPrefix(cfg.NetN[1], "e1000=") || !strings.Contains(cfg.NetN[1], "link_down=1") {
		t.Errorf("the network cards read as %v", cfg.NetN)
	}
	if want := layout.DBRootStorage + ":vm-" + strconv.Itoa(vmid) + "-disk-0"; len(cfg.ScsiN) != 1 || !strings.HasPrefix(cfg.ScsiN[0], want) {
		t.Errorf("the disks read as %v, want one on %s", cfg.ScsiN, want)
	}
	fits(t, config, pve.GetNodesByNodeQemuByVmidConfigAnswer{})

	if _, err := live.c.PutNodesByNodeQemuByVmidConfig(t.Context(), layout.Node, vmid, pve.PutNodesByNodeQemuByVmidConfigRequest{Delete: "net1"}); err != nil {
		t.Fatal(err)
	}
	if cfg := guestConfig(t, vmid); len(cfg.NetN) != 1 || cfg.NetN[0] == "" {
		t.Errorf("with net1 taken away, the network cards read as %v", cfg.NetN)
	}
}

// guestConfig is a virtual machine's configuration on the first node, as the client reads it.
func guestConfig(t *testing.T, vmid int64) *pve.GetNodesByNodeQemuByVmidConfigAnswer {
	t.Helper()

	got, err := live.c.GetNodesByNodeQemuByVmidConfig(t.Context(), layout.Node, vmid)
	if err != nil {
		t.Fatal(err)
	}
	if got.Answer == nil {
		t.Fatalf("the configuration of %d is empty", vmid)
	}

	return got.Answer
}

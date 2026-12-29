//go:build acceptance

package tools_test

import (
	"archive/tar"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// appOVF describes a machine of one processor, 128 MB and a 64 MB disk on a SCSI controller, with one network card, as an OVA's description does.
const appOVF = `<?xml version="1.0" encoding="UTF-8"?>
<Envelope xmlns="http://schemas.dmtf.org/ovf/envelope/1" xmlns:ovf="http://schemas.dmtf.org/ovf/envelope/1" xmlns:rasd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_ResourceAllocationSettingData" xmlns:vssd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_VirtualSystemSettingData">
  <References>
    <File ovf:id="file1" ovf:href="app-disk1.vmdk"/>
  </References>
  <DiskSection>
    <Info>Virtual disk information</Info>
    <Disk ovf:diskId="vmdisk1" ovf:fileRef="file1" ovf:capacity="67108864" ovf:format="http://www.vmware.com/interfaces/specifications/vmdk.html#streamOptimized"/>
  </DiskSection>
  <NetworkSection>
    <Info>The list of logical networks</Info>
    <Network ovf:name="lab"><Description>The lab network</Description></Network>
  </NetworkSection>
  <VirtualSystem ovf:id="app">
    <Info>A virtual machine</Info>
    <Name>app</Name>
    <OperatingSystemSection ovf:id="101">
      <Info>The kind of installed guest operating system</Info>
    </OperatingSystemSection>
    <VirtualHardwareSection>
      <Info>Virtual hardware requirements</Info>
      <System>
        <vssd:ElementName>Virtual Hardware Family</vssd:ElementName>
        <vssd:InstanceID>0</vssd:InstanceID>
        <vssd:VirtualSystemIdentifier>app</vssd:VirtualSystemIdentifier>
        <vssd:VirtualSystemType>vmx-14</vssd:VirtualSystemType>
      </System>
      <Item>
        <rasd:AllocationUnits>hertz * 10^6</rasd:AllocationUnits>
        <rasd:ElementName>1 virtual CPU(s)</rasd:ElementName>
        <rasd:InstanceID>1</rasd:InstanceID>
        <rasd:ResourceType>3</rasd:ResourceType>
        <rasd:VirtualQuantity>1</rasd:VirtualQuantity>
      </Item>
      <Item>
        <rasd:AllocationUnits>byte * 2^20</rasd:AllocationUnits>
        <rasd:ElementName>128MB of memory</rasd:ElementName>
        <rasd:InstanceID>2</rasd:InstanceID>
        <rasd:ResourceType>4</rasd:ResourceType>
        <rasd:VirtualQuantity>128</rasd:VirtualQuantity>
      </Item>
      <Item>
        <rasd:Address>0</rasd:Address>
        <rasd:ElementName>SCSI Controller 0</rasd:ElementName>
        <rasd:InstanceID>3</rasd:InstanceID>
        <rasd:ResourceSubType>lsilogic</rasd:ResourceSubType>
        <rasd:ResourceType>6</rasd:ResourceType>
      </Item>
      <Item>
        <rasd:AddressOnParent>0</rasd:AddressOnParent>
        <rasd:ElementName>Hard Disk 1</rasd:ElementName>
        <rasd:HostResource>ovf:/disk/vmdisk1</rasd:HostResource>
        <rasd:InstanceID>4</rasd:InstanceID>
        <rasd:Parent>3</rasd:Parent>
        <rasd:ResourceType>17</rasd:ResourceType>
      </Item>
      <Item>
        <rasd:AddressOnParent>7</rasd:AddressOnParent>
        <rasd:AutomaticAllocation>true</rasd:AutomaticAllocation>
        <rasd:Connection>lab</rasd:Connection>
        <rasd:ElementName>Network adapter 1</rasd:ElementName>
        <rasd:InstanceID>5</rasd:InstanceID>
        <rasd:ResourceSubType>E1000</rasd:ResourceSubType>
        <rasd:ResourceType>10</rasd:ResourceType>
      </Item>
    </VirtualHardwareSection>
  </VirtualSystem>
</Envelope>
`

// appOVA is an OVA of the machine appOVF describes, its disk empty, served where the nodes reach this machine; the answer is its address.
func appOVA(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	disk := filepath.Join(dir, "app-disk1.vmdk")
	if out, err := exec.CommandContext(t.Context(), "qemu-img", "create", "-q", "-f", "vmdk", "-o", "subformat=streamOptimized", disk, "64M").CombinedOutput(); err != nil { //nolint:gosec // G204: qemu-img, writing into the test's own folder
		t.Fatalf("making the OVA's disk: %v: %s", err, out)
	}
	b, err := os.ReadFile(disk) //nolint:gosec // G304: the disk just made in the test's own folder
	if err != nil {
		t.Fatal(err)
	}

	ova := filepath.Join(dir, "app.ova")
	f, err := os.Create(ova) //nolint:gosec // G304: a file in the test's own folder
	if err != nil {
		t.Fatal(err)
	}
	w := tar.NewWriter(f)
	// an OVA holds its description first
	for _, file := range []struct {
		name string
		body []byte
	}{{"app.ovf", []byte(appOVF)}, {"app-disk1.vmdk", b}} {
		if err := w.WriteHeader(&tar.Header{Name: file.name, Mode: 0o644, Size: int64(len(file.body)), Format: tar.FormatUSTAR}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(file.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	return "http://" + net.JoinHostPort(test.pbs.server, port) + "/app.ova"
}

// An OVA is downloaded to an import storage and a virtual machine made from it, its disks unpacked on the way to a folder storage made for it, first
// as a dry run; then all three are removed.
//
//nolint:paralleltest // the tests share one PVE
func TestAMachineIsImportedFromAnOVA(t *testing.T) {
	const vmid, file, unpack = 952, "lab-app.ova", "lab-unpack"
	volume := layout.BackupStorage + ":import/" + file
	removeLater(t, "storage_remove", map[string]any{"storage": unpack, "confirm": true}, "there is no storage")
	removeLater(t, "guest_delete", map[string]any{"guest": "952", "purge": true, "confirm": true, "wait": 300}, "no guest in the cluster has")
	removeLater(t, "storage_volume_delete", map[string]any{"volid": volume, "confirm": true}, "has no")

	got := suite.Call(t, "storage_download", map[string]any{"storage": layout.BackupStorage, "node": layout.Node, "url": appOVA(t), "filename": file, "wait": 300})
	if got["volid"] != volume {
		t.Fatalf("storage_download = %v", got)
	}

	// the import storage holds no disk images, which PVE unpacks an OVA's disks to on the way
	args := map[string]any{"source": volume, "storage": layout.DBRootStorage, "node": layout.Node, "vmid": vmid, "name": "imported", "dry_run": true}
	if msg := suite.CallErr(t, "guest_import", args); !strings.Contains(msg, "give working_storage") {
		t.Errorf("unpacking to %s = %q", layout.BackupStorage, msg)
	}
	suite.Call(t, "storage_add", map[string]any{"name": unpack, "type": "dir", "settings": map[string]any{"path": "/var/lib/" + unpack, "content": "images", "nodes": layout.Node}})
	args["working_storage"] = unpack

	dry := suite.Call(t, "guest_import", args)
	if said := strings.Join(acctest.Strs(t, dry["changes"], "changes"), " "); !strings.Contains(said, "import-from="+volume+"/app-disk1.vmdk") || !strings.Contains(said, "memory=128") {
		t.Errorf("guest_import as a dry run = %v", dry)
	}

	args["dry_run"] = false
	args["wait"] = 600
	made := suite.Call(t, "guest_import", args)
	if g := acctest.Object(t, made["guest"], "guest"); acctest.Num(t, g["vmid"], "vmid") != vmid || g["name"] != "imported" || !acctest.BoolOf(acctest.Object(t, made["task"], "task")["ok"]) {
		t.Fatalf("guest_import = %v", made)
	}
	if again := suite.Call(t, "guest_import", args); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") {
		t.Errorf("importing it again = %v", again)
	}

	if gone := suite.Call(t, "guest_delete", map[string]any{"guest": "952", "purge": true, "confirm": true, "wait": 300}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("guest_delete = %v", gone)
	}
	if gone := suite.Call(t, "storage_volume_delete", map[string]any{"volid": volume, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("removing the OVA = %v", gone)
	}
	if gone := suite.Call(t, "storage_remove", map[string]any{"storage": unpack, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("removing %s = %v", unpack, gone)
	}
}

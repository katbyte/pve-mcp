package tools

import (
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// A virtual machine is made from an OVA with the settings PVE reads from it, its disks copied to the storage asked and its cards on the bridge, what
// PVE could not carry over said, and settings given in place of the file's.
func TestAVirtualMachineIsImportedFromAnOVA(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.AnswerWhen("GET /nodes/pve1/storage/local/import-metadata", "volume", "import/app.ova", `{"type":"vm","source":"local:import/app.ova",
		"create-args":{"name":"app","memory":2048,"cores":2,"ostype":"l26","scsihw":"virtio-scsi-single"},
		"disks":{"scsi0":{"volid":"local:import/app.ova/app-disk1.vmdk","size":1073741824}},
		"net":{"net0":{"model":"e1000","macaddr":"BC:24:11:00:00:05"}},
		"warnings":[{"type":"ovf-unsupported-device","key":"sound"}]}`)
	p.AnswerWhen("GET /nodes/pve1/storage/local/import-metadata", "volume", "import/ct.tar", `{"type":"ct","source":"local:import/ct.tar"}`)
	p.Answer("GET /cluster/nextid", `"105"`)
	upid := pvetest.UPID("pve1", "qmcreate", "105", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /nodes/pve1/qemu", `"`+upid+`"`)
	p.Then("POST /nodes/pve1/qemu", func(pvetest.Request) {
		ended(p, upid, "qmcreate", "105")
		p.AnswerWhen("GET /cluster/resources", "type", "vm", "["+clusterGuests+`,{"id":"qemu/105","type":"qemu","vmid":105,"name":"app2","node":"pve1","status":"stopped"}]`)
	})
	p.Answer("GET /storage", `[
		{"storage":"local","type":"dir","path":"/var/lib/vz","content":"iso,vztmpl,backup,import","digest":"d1"},
		{"storage":"local-lvm","type":"lvmthin","content":"images,rootdir","digest":"d1"},
		{"storage":"unpack","type":"dir","path":"/srv/unpack","content":"images","digest":"d1"}]`)
	s := session(t, p, writes)

	// an OVA's disks are unpacked on the way to a storage that holds disk images, which local does not
	if msg := s.CallErr(t, "guest_import", map[string]any{"source": "local:import/app.ova", "storage": "local-lvm", "dry_run": true}); !strings.Contains(msg, "local holds no disk images") {
		t.Errorf("unpacking to local = %q", msg)
	}
	dry := s.Call(t, "guest_import", map[string]any{"source": "local:import/app.ova", "storage": "local-lvm", "working_storage": "unpack", "dry_run": true})
	if change := acctest.Strs(t, dry["changes"], "changes")[0]; !strings.Contains(change, "import-working-storage=unpack") || !strings.Contains(change, "scsi0=local-lvm:0,import-from=local:import/app.ova/app-disk1.vmdk") || !strings.Contains(change, "net0=model=e1000,macaddr=BC:24:11:00:00:05,bridge=vmbr0") || len(p.Requests("POST /nodes/pve1/qemu")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}
	if warnings := acctest.Strs(t, dry["warnings"], "warnings"); len(warnings) != 1 || warnings[0] != "ovf-unsupported-device sound" {
		t.Errorf("warnings = %v", warnings)
	}

	got := s.Call(t, "guest_import", map[string]any{"source": "local:import/app.ova", "storage": "local-lvm", "working_storage": "unpack", "name": "app2", "bridge": "vmbr1", "settings": map[string]any{"cores": "4"}})
	sent := sentAs(p.Last("POST /nodes/pve1/qemu"), "vmid", "name", "cores", "memory", "net0", "scsi0", "import-working-storage")
	if sent["vmid"] != `"105"` || sent["import-working-storage"] != `"unpack"` || sent["name"] != `"app2"` || sent["cores"] != `"4"` || sent["memory"] != `"2048"` || sent["net0"] != `"model=e1000,macaddr=BC:24:11:00:00:05,bridge=vmbr1"` {
		t.Errorf("guest_import sent %v", sent)
	}
	if acctest.Object(t, got["guest"], "guest")["vmid"] != 105.0 || !acctest.BoolOf(acctest.Object(t, got["task"], "task")["ok"]) {
		t.Errorf("guest_import = %v", got)
	}

	for in, want := range map[string]string{"app.ova": "with its storage before the colon", "local:import/ct.tar": "only a virtual machine is imported", "nowhere:import/app.ova": `there is no storage "nowhere"`} {
		if msg := s.CallErr(t, "guest_import", map[string]any{"source": in, "storage": "local-lvm"}); !strings.Contains(msg, want) {
			t.Errorf("source %s = %q", in, msg)
		}
	}
	if msg := s.CallErr(t, "guest_import", map[string]any{"source": "local:import/app.ova", "storage": ""}); !strings.Contains(msg, "storage is required") {
		t.Errorf("no storage = %q", msg)
	}
}

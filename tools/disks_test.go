package tools

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// diskCluster is the canned cluster with pve1's disks: the one PVE is on, in LVM, a spare that is empty, and an SSD with partitions.
func diskCluster(t *testing.T) *pvetest.Server {
	t.Helper()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/disks/list", `[
		{"devpath":"/dev/vda","size":34359738368,"model":"QEMU HARDDISK","type":"hdd","health":"UNKNOWN","used":"LVM","gpt":1,"wearout":"N/A"},
		{"devpath":"/dev/vdb","size":4294967296,"serial":"pve-mcp-spare","type":"hdd","health":"UNKNOWN","gpt":0,"wearout":"N/A"},
		{"devpath":"/dev/sdc","size":256060514304,"model":"Made-up SSD","type":"ssd","health":"PASSED","wearout":97,"used":"partitions","gpt":1}]`)
	p.Answer("GET /nodes/pve1/disks/lvm", `{"leaf":0,"children":[{"leaf":0,"name":"pve","size":34000000000,"free":4000000000,"children":[{"leaf":1,"name":"/dev/vda3","size":34000000000,"free":4000000000}]}]}`)
	p.Answer("GET /nodes/pve1/disks/lvmthin", `[{"lv":"data","vg":"pve","lv_size":20000000000,"used":2000000000,"metadata_size":200000000,"metadata_used":1000000}]`)
	p.Answer("GET /nodes/pve1/disks/directory", `[]`)
	p.Answer("GET /nodes/pve1/disks/zfs", `[]`)

	return p
}

// A node's disks are listed with what uses them and their health, and storage is made on a free one and taken apart, an LVM-thin pool by its
// volume group.
func TestDisksAreListedAndMadeIntoStorage(t *testing.T) {
	t.Parallel()

	p := diskCluster(t)
	made := pvetest.UPID("pve1", "zfscreate", "tank", "root@pam!mcp", time.Now().Unix())
	gone := pvetest.UPID("pve1", "zfsremove", "tank", "root@pam!mcp", time.Now().Unix()+1)
	p.Answer("GET /nodes/pve1/disks/smart", `{"health":"PASSED","type":"ata","attributes":[{"id":"  5","name":"Reallocated_Sector_Ct","value":100,"worst":100,"threshold":10,"raw":"0"}]}`)
	p.Answer("POST /nodes/pve1/disks/zfs", `"`+made+`"`)
	p.Then("POST /nodes/pve1/disks/zfs", func(pvetest.Request) {
		ended(p, made, "zfscreate", "tank")
		p.Answer("GET /nodes/pve1/disks/zfs", `[{"name":"tank","size":4000000000,"alloc":100000,"free":3999900000,"frag":0,"dedup":1,"health":"ONLINE"}]`)
	})
	p.Answer("DELETE /nodes/pve1/disks/zfs/tank", `"`+gone+`"`)
	p.Then("DELETE /nodes/pve1/disks/zfs/tank", func(pvetest.Request) { ended(p, gone, "zfsremove", "tank") })
	s := session(t, p, everything)

	listed := s.Call(t, "node_disk_list", map[string]any{"node": "pve1", "disk": "/dev/sdc"})
	rows := acctest.Rows(t, listed["disks"], "disks")
	if len(rows) != 3 || rows[0]["disk"] != "/dev/sdc" || rows[0]["wearout"] != "97" || rows[1]["used_by"] != "LVM" || acctest.BoolOf(rows[2]["gpt"]) {
		t.Fatalf("node_disk_list = %v", listed)
	}
	if smart := acctest.Object(t, listed["smart"], "smart"); smart["health"] != "PASSED" || len(acctest.RowsOfAny(smart["attributes"])) != 1 || p.Last("GET /nodes/pve1/disks/smart").Query.Get("disk") != "/dev/sdc" {
		t.Errorf("the health report = %v", smart)
	}
	if free := acctest.Rows(t, s.Call(t, "node_disk_list", map[string]any{"node": "pve1", "unused": true})["disks"], "disks"); len(free) != 1 || free[0]["disk"] != "/dev/vdb" {
		t.Errorf("the free disks = %v", free)
	}

	storages := acctest.Rows(t, s.Call(t, "node_disk_storage_list", map[string]any{"node": "pve1"})["storages"], "storages")
	if len(storages) != 2 || storages[0]["kind"] != "lvm" || !slices.Equal(acctest.Strs(t, storages[0]["disks"], "disks"), []string{"/dev/vda3"}) || storages[1]["volume_group"] != "pve" || acctest.Decimal(t, storages[1]["free_bytes"], "free_bytes") != 18000000000 {
		t.Errorf("node_disk_storage_list = %v", storages)
	}

	pool := s.Call(t, "node_disk_storage_create", map[string]any{"node": "pve1", "kind": "zfs", "name": "tank", "disks": []any{"/dev/vdb"}, "wait": 5})
	if sent := sentAs(p.Last("POST /nodes/pve1/disks/zfs"), "name", "devices", "raidlevel", "compression", "ashift", "add_storage"); sent["devices"] != `"/dev/vdb"` || sent["raidlevel"] != `"single"` || sent["compression"] != `"on"` || sent["ashift"] != "12" || sent["add_storage"] != "1" {
		t.Errorf("making the pool sent %v", sent)
	}
	if acctest.Object(t, pool["storage"], "storage")["health"] != "ONLINE" || len(acctest.Strs(t, pool["changes"], "changes")) != 2 {
		t.Errorf("node_disk_storage_create = %v", pool)
	}
	if again := s.Call(t, "node_disk_storage_create", map[string]any{"node": "pve1", "kind": "lvmthin", "name": "data", "disks": []any{"/dev/vdb"}}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") {
		t.Errorf("a pool there already = %v", again)
	}
	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"node": "pve1", "kind": "directory", "name": "big", "disks": []any{"/dev/vda"}}, "is in use, by LVM"},
		{map[string]any{"node": "pve1", "kind": "lvm", "name": "big", "disks": []any{"/dev/vdb", "/dev/sdc"}}, "is made on one disk"},
		{map[string]any{"node": "pve1", "kind": "btrfs", "name": "big", "disks": []any{"/dev/vdb"}}, "is not lvm, lvmthin, directory or zfs"},
		{map[string]any{"node": "pve1", "kind": "zfs", "name": "Big Pool", "disks": []any{"/dev/vdb"}}, "is not a storage name PVE takes"},
		{map[string]any{"node": "pve1", "kind": "zfs", "name": "big", "disks": []any{"/dev/nvme9"}, "wait": 5}, "has no disk /dev/nvme9"},
	} {
		if msg := s.CallErr(t, "node_disk_storage_create", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%v = %q, want %q", c.args, msg, c.says)
		}
	}

	if asked := s.Call(t, "node_disk_storage_delete", map[string]any{"node": "pve1", "kind": "lvmthin", "name": "data"}); !slices.Contains(acctest.Strs(t, asked["would_go"], "would_go"), "the lvmthin storage data on pve1, and all it holds") {
		t.Errorf("without confirm = %v", asked)
	}
	if got := s.Call(t, "node_disk_storage_delete", map[string]any{"node": "pve1", "kind": "zfs", "name": "tank", "wipe_disks": true, "wait": 5, "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("node_disk_storage_delete = %v", got)
	}
	if q := p.Last("DELETE /nodes/pve1/disks/zfs/tank").Query; q.Get("cleanup-config") != "1" || q.Get("cleanup-disks") != "1" {
		t.Errorf("taking the pool apart sent %v", q)
	}
}

// A free disk is given a partition table and one with partitions wiped; one LVM uses is never wiped.
func TestDisksArePartitionedAndWiped(t *testing.T) {
	t.Parallel()

	p := diskCluster(t)
	gpt := pvetest.UPID("pve1", "diskinit", "vdb", "root@pam!mcp", time.Now().Unix())
	wipe := pvetest.UPID("pve1", "wipedisk", "sdc", "root@pam!mcp", time.Now().Unix()+1)
	p.Answer("POST /nodes/pve1/disks/initgpt", `"`+gpt+`"`)
	p.Then("POST /nodes/pve1/disks/initgpt", func(pvetest.Request) {
		ended(p, gpt, "diskinit", "vdb")
		p.Answer("GET /nodes/pve1/disks/list", `[{"devpath":"/dev/vdb","size":4294967296,"type":"hdd","gpt":1}]`)
	})
	p.Answer("PUT /nodes/pve1/disks/wipedisk", `"`+wipe+`"`)
	p.Then("PUT /nodes/pve1/disks/wipedisk", func(pvetest.Request) { ended(p, wipe, "wipedisk", "sdc") })
	loginAnswered(p)
	s := session(t, p, asRoot(t, p))

	// PVE wipes a disk only for root signed in with its password
	if msg := session(t, p, everything).CallErr(t, "node_disk_wipe", map[string]any{"node": "pve1", "disk": "/dev/sdc", "confirm": true}); !strings.Contains(msg, "--root-password-file") || len(p.Requests("PUT /nodes/pve1/disks/wipedisk")) != 0 {
		t.Errorf("wiping without root's password = %q", msg)
	}

	if msg := s.CallErr(t, "node_disk_wipe", map[string]any{"node": "pve1", "disk": "/dev/vda", "confirm": true}); !strings.Contains(msg, "is in use, by LVM") {
		t.Errorf("wiping the disk PVE is on = %q", msg)
	}
	if asked := s.Call(t, "node_disk_wipe", map[string]any{"node": "pve1", "disk": "/dev/sdc"}); !slices.Equal(acctest.Strs(t, asked["would_go"], "would_go"), []string{"what is on /dev/sdc (Made-up SSD) of pve1, its partitions with it"}) {
		t.Errorf("without confirm = %v", asked)
	}
	if got := s.Call(t, "node_disk_wipe", map[string]any{"node": "pve1", "disk": "/dev/sdc", "wait": 5, "confirm": true}); !acctest.BoolOf(got["removed"]) || p.Last("PUT /nodes/pve1/disks/wipedisk").Sent("disk") != `"/dev/sdc"` {
		t.Errorf("node_disk_wipe = %v", got)
	}
	if got := s.Call(t, "node_disk_initgpt", map[string]any{"node": "pve1", "disk": "/dev/sdc"}); !strings.Contains(acctest.Str(got["note"]), "has a GPT partition table already") {
		t.Errorf("a disk with one already = %v", got)
	}

	got := s.Call(t, "node_disk_initgpt", map[string]any{"node": "pve1", "disk": "/dev/vdb", "wait": 5})
	if !acctest.BoolOf(acctest.Object(t, got["disk"], "disk")["gpt"]) || p.Last("POST /nodes/pve1/disks/initgpt").Sent("disk") != `"/dev/vdb"` {
		t.Errorf("node_disk_initgpt = %v", got)
	}
}

// Storage of each kind is described on a dry run, an LVM-thin pool is taken apart by its volume group, a folder made on a disk is listed, and a disk
// is refused or only described as it is used.
func TestDiskStorageOfEachKindIsDescribedAndTakenApart(t *testing.T) {
	t.Parallel()

	p := diskCluster(t)
	p.Answer("GET /nodes/pve1/disks/list", `[
		{"devpath":"/dev/vdb","size":4294967296,"type":"hdd","health":"UNKNOWN","gpt":0,"wearout":"N/A"},
		{"devpath":"/dev/vdc","size":4294967296,"type":"hdd","health":"UNKNOWN","used":"partitions","gpt":0,"wearout":"N/A"}]`)
	p.Answer("GET /nodes/pve1/disks/directory", `[{"path":"/mnt/pve/backups","device":"/dev/vdd1","type":"ext4","options":"defaults","unitfile":"mnt-pve-backups.mount"}]`)
	p.Answer("GET /nodes/pve1/disks/smart", `{"health":"OK","type":"text","text":"SMART Health Status: OK\nTemperature: 30 C\n"}`)
	gone := pvetest.UPID("pve1", "lvmthinremove", "data", "root@pam!mcp", time.Now().Unix())
	p.Answer("DELETE /nodes/pve1/disks/lvmthin/data", `"`+gone+`"`)
	p.Then("DELETE /nodes/pve1/disks/lvmthin/data", func(pvetest.Request) { ended(p, gone, "lvmthinremove", "data") })
	s := session(t, p, everything)

	storages := acctest.Rows(t, s.Call(t, "node_disk_storage_list", map[string]any{"node": "pve1"})["storages"], "storages")
	folder := slices.IndexFunc(storages, func(r map[string]any) bool { return r["kind"] == "directory" })
	if folder < 0 || storages[folder]["name"] != "backups" || storages[folder]["filesystem"] != "ext4" {
		t.Errorf("node_disk_storage_list = %v", storages)
	}
	if smart := acctest.Object(t, s.Call(t, "node_disk_list", map[string]any{"node": "pve1", "disk": "/dev/vdb"})["smart"], "smart"); !slices.Equal(acctest.Strs(t, smart["text"], "text"), []string{"SMART Health Status: OK", "Temperature: 30 C"}) {
		t.Errorf("a health report given as text = %v", smart)
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"node_disk_storage_create", map[string]any{"node": "pve1", "kind": "zfs", "name": "big", "disks": []any{}}, "give the disks to make it on"},
		{"node_disk_storage_delete", map[string]any{"node": "pve1", "kind": "btrfs", "name": "data"}, `kind "btrfs" is not lvm, lvmthin, directory or zfs`},
		{"node_disk_storage_delete", map[string]any{"node": "pve1", "kind": "zfs", "name": "tank"}, "pve1 has no zfs storage tank: node_disk_storage_list lists what it has"},
		{"node_disk_initgpt", map[string]any{"node": "pve1", "disk": "/dev/vdc"}, "/dev/vdc on pve1 has partitions on it: node_disk_wipe empties it first"},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		said string
	}{
		{"node_disk_storage_create", map[string]any{"node": "pve1", "kind": "directory", "name": "big", "disks": []any{"/dev/vdb"}, "dry_run": true}, "would make an ext4 folder big on /dev/vdb"},
		{"node_disk_storage_create", map[string]any{"node": "pve1", "kind": "lvm", "name": "big", "disks": []any{"/dev/vdb"}, "dry_run": true}, "would make the lvm storage big on /dev/vdb"},
		{"node_disk_initgpt", map[string]any{"node": "pve1", "disk": "/dev/vdb", "dry_run": true}, "would give /dev/vdb on pve1 a GPT partition table"},
	} {
		got := s.Call(t, c.tool, c.args)
		if said := strings.Join(acctest.Strs(t, got["changes"], "changes"), " "); !strings.Contains(said, c.said) {
			t.Errorf("%s's dry run = %v, want %q in what it says", c.tool, got, c.said)
		}
	}
	if gone := acctest.Strs(t, s.Call(t, "node_disk_storage_delete", map[string]any{"node": "pve1", "kind": "lvm", "name": "pve", "wipe_disks": true})["would_go"], "would_go"); !slices.Contains(gone, "what is on /dev/vda3, wiped") {
		t.Errorf("taking apart a volume group and wiping its disks would take = %v", gone)
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}

	s.Call(t, "node_disk_storage_delete", map[string]any{"node": "pve1", "kind": "lvmthin", "name": "data", "confirm": true, "wait": 5})
	if q := p.Last("DELETE /nodes/pve1/disks/lvmthin/data").Query; q.Get("volume-group") != "pve" || q.Get("cleanup-disks") != "0" {
		t.Errorf("taking the thin pool apart asked %v", q)
	}
}

package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// The made-up password of an SMB share, which only its file holds.
const sharePassword = "share-password-1"

// Storage of any kind is added by PVE's own settings, its secret read from a file and never answered; one there already the same way is left, and
// one set otherwise, or a secret given as a setting, refused.
func TestStorageOfAnyKindIsAdded(t *testing.T) {
	t.Parallel()

	p := bothOnline(t)
	p.Answer("POST /storage", `{"storage":"share","type":"cifs"}`)
	p.Then("POST /storage", func(pvetest.Request) {
		p.Answer("GET /storage", `[{"storage":"share","type":"cifs","server":"192.0.2.60","share":"pve","username":"pve","content":"iso,backup","digest":"d2"}]`)
		p.Answer("GET /storage/share", `{"storage":"share","type":"cifs","server":"192.0.2.60","share":"pve","username":"pve","content":"iso,backup","digest":"d2"}`)
	})
	p.Answer("GET /nodes/pve1/storage/share/status", `{"active":1,"enabled":1,"type":"cifs","total":100,"used":1}`)
	p.Answer("GET /nodes/pve2/storage/share/status", `{"active":1,"enabled":1,"type":"cifs","total":100,"used":1}`)
	s := session(t, p, everything)
	s.Secret(sharePassword)

	file := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(file, []byte(sharePassword+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"name": "share", "type": "cifs", "settings": map[string]any{"server": "192.0.2.60", "share": "pve", "username": "pve", "content": "iso,backup"}, "secret_files": map[string]any{"password": file}}

	if dry := s.Call(t, "storage_add", with(args, "dry_run", true)); len(acctest.Strs(t, dry["changes"], "changes")) != 2 || len(p.Requests("POST /storage")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}
	got := s.Call(t, "storage_add", args)
	sent := sentAs(p.Last("POST /storage"), "storage", "type", "server", "share", "username", "content", "password")
	if sent["type"] != `"cifs"` || sent["share"] != `"pve"` || sent["password"] != `"`+sharePassword+`"` {
		t.Errorf("adding it sent %v", sent)
	}
	if st := acctest.Object(t, got["storage"], "storage"); st["type"] != "cifs" || got["note"] != nil {
		t.Errorf("storage_add = %v", got)
	}

	// the same storage, its content in another order, is there already
	if again := s.Call(t, "storage_add", with(args, "settings", map[string]any{"server": "192.0.2.60", "share": "pve", "content": "backup,iso"})); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") || len(p.Requests("POST /storage")) != 1 {
		t.Errorf("adding it again = %v", again)
	}
	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"name": "share", "type": "nfs", "settings": map[string]any{"server": "192.0.2.60"}}, "of kind cifs, set otherwise"},
		{map[string]any{"name": "share", "type": "cifs", "settings": map[string]any{"server": "192.0.2.61"}}, "set otherwise (server): storage_update changes it"},
		{map[string]any{"name": "nas", "type": "cifs", "settings": map[string]any{"password": sharePassword}}, "is never taken as a setting"},
		{map[string]any{"name": "nas", "type": "cifs", "settings": map[string]any{"server": "192.0.2.60"}, "secret_files": map[string]any{"token": file}}, "is not a secret a storage has"},
		{map[string]any{"name": "nas", "type": "ntfs", "settings": map[string]any{"path": "/srv"}}, "is not a kind of storage PVE has"},
		{map[string]any{"name": "Nas", "type": "dir", "settings": map[string]any{"path": "/srv"}}, "is not a name PVE takes"},
	} {
		if msg := s.CallErr(t, "storage_add", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%v = %q, want %q", c.args, msg, c.says)
		}
	}
}

// A storage's settings are changed by what differs, its lists compared as lists, and sent with the digest they were read with.
func TestAStoragesSettingsAreChanged(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /storage/local", `{"storage":"local","type":"dir","path":"/var/lib/vz","content":"iso,vztmpl,backup","nodes":"pve1","digest":"d1"}`)
	p.Answer("PUT /storage/local", `null`)
	s := session(t, p, everything)

	if same := s.Call(t, "storage_update", map[string]any{"storage": "local", "settings": map[string]any{"content": "backup,iso,vztmpl"}}); !strings.Contains(acctest.Str(same["note"]), "nothing needed doing") || len(p.Requests("PUT /storage/local")) != 0 {
		t.Errorf("the same content in another order = %v", same)
	}
	got := s.Call(t, "storage_update", map[string]any{"storage": "local", "settings": map[string]any{"prune-backups": "keep-last=3"}, "remove": []any{"nodes"}})
	if !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"set prune-backups to keep-last=3", "took away nodes, which was pve1"}) {
		t.Errorf("storage_update = %v", got)
	}
	if sent := sentAs(p.Last("PUT /storage/local"), "prune-backups", "delete", "digest"); sent["delete"] != `"nodes"` || sent["digest"] != `"d1"` {
		t.Errorf("changing it sent %v", sent)
	}
	if msg := s.CallErr(t, "storage_update", map[string]any{"storage": "attic", "settings": map[string]any{"disable": "1"}}); !strings.Contains(msg, `there is no storage "attic"`) {
		t.Errorf("a storage there is not = %q", msg)
	}
}

// What a server offers is found from a node, a backup server's password read from its file.
func TestWhatAServerOffersIsFound(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/scan/nfs", `[{"path":"/tank/pve","options":"192.0.2.0/24"},{"path":"/tank/iso","options":"*"}]`)
	p.Answer("GET /nodes/pve1/scan/pbs", `[{"store":"store1","comment":"the lab's"}]`)
	s := session(t, p, everything)
	s.Secret(sharePassword)

	found := acctest.Rows(t, s.Call(t, "storage_scan", map[string]any{"node": "pve1", "kind": "nfs", "server": "192.0.2.60"})["found"], "found")
	if len(found) != 2 || found[0]["path"] != "/tank/pve" || p.Last("GET /nodes/pve1/scan/nfs").Query.Get("server") != "192.0.2.60" {
		t.Errorf("the exports = %v", found)
	}

	file := filepath.Join(t.TempDir(), "password")
	_ = os.WriteFile(file, []byte(sharePassword+"\n"), 0o600)
	stores := acctest.Rows(t, s.Call(t, "storage_scan", map[string]any{"node": "pve1", "kind": "pbs", "server": "192.0.2.10", "username": "pve@pbs", "password_file": file})["found"], "found")
	if q := p.Last("GET /nodes/pve1/scan/pbs").Query; len(stores) != 1 || stores[0]["store"] != "store1" || q.Get("password") != sharePassword || q.Get("username") != "pve@pbs" {
		t.Errorf("the datastores = %v, asked with %v", stores, q)
	}
	if msg := s.CallErr(t, "storage_scan", map[string]any{"node": "pve1", "kind": "pbs", "server": "192.0.2.10"}); !strings.Contains(msg, "username and password_file") {
		t.Errorf("a backup server without a password = %q", msg)
	}
}

// A file is downloaded to a storage by address, what it is told by its name, and an OCI image pulled; a file there already is left.
func TestFilesAreDownloadedToAStorage(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	got := pvetest.UPID("pve1", "download", "local", "root@pam!mcp", time.Now().Unix())
	pulled := pvetest.UPID("pve1", "download", "local", "root@pam!mcp", time.Now().Unix()+1)
	p.Answer("GET /nodes/pve1/storage/local/content", `[{"volid":"local:iso/old.iso","content":"iso","size":1000,"format":"iso"}]`)
	p.Answer("POST /nodes/pve1/storage/local/download-url", `"`+got+`"`)
	p.Then("POST /nodes/pve1/storage/local/download-url", func(pvetest.Request) {
		ended(p, got, "download", "local")
		p.Answer("GET /nodes/pve1/storage/local/content", `[{"volid":"local:vztmpl/mini.tar.gz","content":"vztmpl","size":3000000,"format":"tgz"}]`)
	})
	p.Answer("POST /nodes/pve1/storage/local/oci-registry-pull", `"`+pulled+`"`)
	p.Then("POST /nodes/pve1/storage/local/oci-registry-pull", func(pvetest.Request) {
		ended(p, pulled, "download", "local")
		p.Answer("GET /nodes/pve1/storage/local/content", `[{"volid":"local:vztmpl/mini.tar.gz","content":"vztmpl"},{"volid":"local:vztmpl/alpine_3.21.tar","content":"vztmpl"}]`)
	})
	s := session(t, p, everything)

	out := s.Call(t, "storage_download", map[string]any{"storage": "local", "url": "https://example.net/images/mini.tar.gz", "checksum": "abc123", "wait": 5})
	sent := sentAs(p.Last("POST /nodes/pve1/storage/local/download-url"), "url", "filename", "content", "checksum", "checksum-algorithm", "verify-certificates")
	if sent["filename"] != `"mini.tar.gz"` || sent["content"] != `"vztmpl"` || sent["checksum-algorithm"] != `"sha256"` || sent["verify-certificates"] != `"1"` {
		t.Errorf("downloading sent %v", sent)
	}
	if out["volid"] != "local:vztmpl/mini.tar.gz" {
		t.Errorf("storage_download = %v", out)
	}
	if again := s.Call(t, "storage_download", map[string]any{"storage": "local", "url": "https://example.net/other/mini.tar.gz"}); !strings.Contains(acctest.Str(again["note"]), "has mini.tar.gz already") {
		t.Errorf("a file there already = %v", again)
	}

	if oci := s.Call(t, "storage_download", map[string]any{"storage": "local", "oci": "docker.io/library/alpine:3.21", "wait": 5}); oci["volid"] != "local:vztmpl/alpine_3.21.tar" || p.Last("POST /nodes/pve1/storage/local/oci-registry-pull").Sent("reference") != `"docker.io/library/alpine:3.21"` {
		t.Errorf("pulling an OCI image = %v", oci)
	}
	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"storage": "local", "url": "https://example.net/a.iso", "oci": "docker.io/library/alpine:3.21"}, "give url or oci, one of them"},
		{map[string]any{"storage": "local-lvm", "url": "https://example.net/a.iso"}, "does not hold iso files"},
	} {
		if msg := s.CallErr(t, "storage_download", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%v = %q, want %q", c.args, msg, c.says)
		}
	}
}

// A backup's notes are changed and it is protected, which keeps it from removal; one unprotected is removed, a guest's disk is not, and the backups
// a storage's keep settings would prune are listed and pruned. What a backup holds of its guest is read line by line.
func TestBackupsAreKeptChangedPrunedAndRead(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	oldSeconds := time.Now().Add(-72 * time.Hour).Unix()
	gone := pvetest.UPID("pve1", "imgdel", "local", "root@pam!mcp", time.Now().Unix())
	pruned := pvetest.UPID("pve1", "prunebackups", "local", "root@pam!mcp", time.Now().Unix()+1)
	p.Answer("GET /nodes/pve1/storage/local/content", `[{"volid":"local:backup/vzdump-qemu-100-old.vma.zst","content":"backup","vmid":100,"size":2147483648,"ctime":`+itoa(oldSeconds)+`,"protected":1},{"volid":"local:backup/vzdump-qemu-100-new.vma.zst","content":"backup","vmid":100,"size":1073741824}]`)
	p.Answer("PUT /nodes/pve1/storage/local/content/local:backup/vzdump-qemu-100-new.vma.zst", `null`)
	p.Answer("DELETE /nodes/pve1/storage/local/content/local:backup/vzdump-qemu-100-new.vma.zst", `"`+gone+`"`)
	p.Then("DELETE /nodes/pve1/storage/local/content/local:backup/vzdump-qemu-100-new.vma.zst", func(pvetest.Request) { ended(p, gone, "imgdel", "local") })
	p.Answer("GET /nodes/pve1/storage/local-lvm/content", `[{"volid":"local-lvm:vm-100-disk-0","content":"images","vmid":100,"size":8589934592}]`)
	p.Answer("GET /nodes/pve1/qemu/100/config", `{"name":"web","scsi0":"local-lvm:vm-100-disk-0,size=8G","digest":"c1"}`)
	p.Answer("GET /nodes/pve1/storage/local/prunebackups", `[{"volid":"local:backup/vzdump-qemu-100-old.vma.zst","vmid":100,"type":"qemu","ctime":`+itoa(oldSeconds)+`,"mark":"protected"},{"volid":"local:backup/vzdump-qemu-100-mid.vma.zst","vmid":100,"type":"qemu","ctime":`+itoa(oldSeconds+3600)+`,"mark":"remove"},{"volid":"local:backup/vzdump-qemu-100-new.vma.zst","vmid":100,"type":"qemu","ctime":`+itoa(oldSeconds+7200)+`,"mark":"keep"}]`)
	p.Answer("DELETE /nodes/pve1/storage/local/prunebackups", `"`+pruned+`"`)
	p.Then("DELETE /nodes/pve1/storage/local/prunebackups", func(pvetest.Request) { ended(p, pruned, "prunebackups", "local") })
	p.Answer("GET /nodes/pve1/vzdump/extractconfig", `"#made by the live tests\nboot: order=scsi0\nmemory: 512\nname: web\n"`)
	s := session(t, p, everything)

	newest := "local:backup/vzdump-qemu-100-new.vma.zst"
	changed := s.Call(t, "storage_volume_update", map[string]any{"volid": newest, "notes": "before the upgrade", "protected": false})
	if !slices.Equal(acctest.Strs(t, changed["changes"], "changes"), []string{`set its notes to "before the upgrade"`}) || p.Last("PUT /nodes/pve1/storage/local/content/"+newest).Sent("notes") != `"before the upgrade"` {
		t.Errorf("storage_volume_update = %v", changed)
	}

	if msg := s.CallErr(t, "storage_volume_delete", map[string]any{"volid": "local:backup/vzdump-qemu-100-old.vma.zst", "confirm": true}); !strings.Contains(msg, "is protected") {
		t.Errorf("removing a protected backup = %q", msg)
	}
	if msg := s.CallErr(t, "storage_volume_delete", map[string]any{"volid": "local-lvm:vm-100-disk-0", "confirm": true}); !strings.Contains(msg, "is 100 (web)'s scsi0") {
		t.Errorf("removing a guest's disk = %q", msg)
	}
	if asked := s.Call(t, "storage_volume_delete", map[string]any{"volid": newest}); !slices.Equal(acctest.Strs(t, asked["would_go"], "would_go"), []string{newest + ", backup of 1.0 GiB, from local"}) {
		t.Errorf("without confirm = %v", asked)
	}
	if out := s.Call(t, "storage_volume_delete", map[string]any{"volid": newest, "wait": 5, "confirm": true}); !acctest.BoolOf(out["removed"]) {
		t.Errorf("storage_volume_delete = %v", out)
	}

	asked := s.Call(t, "backup_prune", map[string]any{"storage": "local", "guest": "web", "keep": "keep-last=1"})
	if rows := acctest.Rows(t, asked["backups"], "backups"); len(rows) != 3 || rows[0]["mark"] != "keep" || len(acctest.Strs(t, asked["would_go"], "would_go")) != 1 {
		t.Errorf("without confirm = %v", asked)
	}
	if q := p.Last("GET /nodes/pve1/storage/local/prunebackups").Query; q.Get("prune-backups") != "keep-last=1" || q.Get("vmid") != "100" || q.Get("type") != "qemu" {
		t.Errorf("working out what goes asked %v", q)
	}
	if out := s.Call(t, "backup_prune", map[string]any{"storage": "local", "guest": "web", "keep": "keep-last=1", "wait": 5, "confirm": true}); !acctest.BoolOf(out["removed"]) || len(p.Requests("DELETE /nodes/pve1/storage/local/prunebackups")) != 1 {
		t.Errorf("backup_prune = %v", out)
	}
	if msg := s.CallErr(t, "backup_prune", map[string]any{"storage": "local", "keep": "last=1"}); !strings.Contains(msg, "is not which backups to keep") {
		t.Errorf("keep not as PVE writes it = %q", msg)
	}

	config := s.Call(t, "backup_config", map[string]any{"volid": newest})
	if lines := acctest.Strs(t, config["config"], "config"); len(lines) != 4 || lines[3] != "name: web" || p.Last("GET /nodes/pve1/vzdump/extractconfig").Query.Get("volume") != newest {
		t.Errorf("backup_config = %v", config)
	}
}

// A storage's tools refuse what cannot be before asking PVE, read a storage's secrets from their files and never take one as a setting, leave a
// backup already as asked alone, and change nothing on a dry run.
func TestStorageToolsRefuseReadSecretsAndOnlyDescribe(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	keyring, password := filepath.Join(dir, "keyring"), filepath.Join(dir, "password")
	for file, held := range map[string]string{keyring: "[client.admin]\n\tkey = made-up\n", password: "hunter2\n"} {
		if err := os.WriteFile(file, []byte(held), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backup := "local:backup/vzdump-qemu-100-2026_12_20-02_00_00.vma.zst"
	upid := pvetest.UPID("pve1", "download", "local", "root@pam!mcp", time.Now().Unix())

	p := cluster(t)
	p.Answer("GET /storage/local", `{"storage":"local","type":"dir","path":"/var/lib/vz","content":"iso,vztmpl,backup","digest":"d1"}`)
	p.Answer("GET /nodes/pve1/scan/iscsi", `[{"target":"iqn.2026-12.net.example:lab","portal":"192.0.2.70:3260"}]`)
	p.Answer("GET /nodes/pve1/scan/lvmthin", `[{"lv":"data"}]`)
	p.Answer("GET /nodes/pve1/scan/lvm", `[{"vg":"pve"}]`)
	p.Answer("GET /nodes/pve1/storage/local/content", `[{"volid":"`+backup+`","content":"backup","vmid":100,"notes":"before the upgrade","protected":0}]`)
	p.Answer("GET /nodes/pve1/storage/local/prunebackups", `[{"volid":"`+backup+`","vmid":100,"type":"qemu","mark":"keep"}]`)
	p.Answer("POST /nodes/pve1/storage/local/download-url", `"`+upid+`"`)
	p.Answer("GET /nodes/pve1/tasks/"+upid+"/status", `{"upid":"`+upid+`","node":"pve1","status":"running","type":"download","id":"local","user":"root@pam"}`)
	s := session(t, p, everything)

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"storage_update", map[string]any{"storage": "local"}, "give settings to set, remove to take away, or secret_files"},
		{"storage_update", map[string]any{"storage": "local", "settings": map[string]any{"password": "x"}}, "password is a secret and is never taken as a setting"},
		{"storage_update", map[string]any{"storage": "local", "secret_files": map[string]any{"token": keyring}}, "token is not a secret a storage has"},
		{"storage_update", map[string]any{"storage": "local", "secret_files": map[string]any{"keyring": dir}}, "is not a file holding a keyring"},
		{"storage_update", map[string]any{"storage": "local", "secret_files": map[string]any{"keyring": filepath.Join(dir, "none")}}, "the keyring file:"},
		{"storage_scan", map[string]any{"node": "pve1", "kind": "nfs"}, "server is required for nfs"},
		{"storage_scan", map[string]any{"node": "pve1", "kind": "iscsi"}, "portal is required for iscsi"},
		{"storage_scan", map[string]any{"node": "pve1", "kind": "lvmthin"}, "volume_group is required for lvmthin"},
		{"storage_scan", map[string]any{"node": "pve1", "kind": "ceph"}, `kind "ceph" is not nfs, cifs, pbs, iscsi, lvm, lvmthin or zfs`},
		{"storage_download", map[string]any{"storage": "local", "url": "not an address"}, `"not an address" is not an address to download from`},
		{"storage_download", map[string]any{"storage": "local", "oci": "docker.io/library/alpine:3.21", "checksum": "abc"}, "an OCI image is checked by its registry"},
		{"storage_volume_update", map[string]any{"volid": backup}, "give notes or protected"},
		{"storage_volume_update", map[string]any{"volid": "nocolon", "notes": "x"}, `"nocolon" is not a volume's id`},
		{"storage_volume_update", map[string]any{"volid": "local:backup/none.vma.zst", "notes": "x"}, "local on pve1 has no local:backup/none.vma.zst"},
		{"storage_volume_delete", map[string]any{"volid": "local:backup/none.vma.zst"}, "local on pve1 has no local:backup/none.vma.zst"},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}

	secrets := s.Call(t, "storage_update", map[string]any{"storage": "local", "secret_files": map[string]any{"keyring": keyring, "password": password}, "dry_run": true})
	if said := strings.Join(acctest.Strs(t, secrets["changes"], "changes"), " "); !strings.Contains(said, "would set its keyring to the one in "+keyring) || strings.Contains(fmt.Sprint(secrets), "made-up") || strings.Contains(fmt.Sprint(secrets), "hunter2") {
		t.Errorf("secrets from their files = %v", secrets)
	}

	for kind, args := range map[string]map[string]any{
		"iscsi":   {"node": "pve1", "kind": "iscsi", "portal": "192.0.2.70"},
		"lvmthin": {"node": "pve1", "kind": "lvmthin", "volume_group": "pve"},
		"lvm":     {"node": "pve1", "kind": "lvm"},
	} {
		if found := acctest.Rows(t, s.Call(t, "storage_scan", args)["found"], "found"); len(found) != 1 {
			t.Errorf("scanning for %s = %v", kind, found)
		}
	}
	if p.Last("GET /nodes/pve1/scan/lvmthin").Query.Get("vg") != "pve" || p.Last("GET /nodes/pve1/scan/iscsi").Query.Get("portal") != "192.0.2.70" {
		t.Errorf("scanned with %v and %v", p.Last("GET /nodes/pve1/scan/lvmthin").Query, p.Last("GET /nodes/pve1/scan/iscsi").Query)
	}

	if same := s.Call(t, "storage_volume_update", map[string]any{"volid": backup, "notes": "before the upgrade", "protected": false}); !strings.Contains(acctest.Str(same["note"]), "nothing needed doing") {
		t.Errorf("a backup already as asked = %v", same)
	}
	if dry := s.Call(t, "storage_volume_update", map[string]any{"volid": backup, "protected": true, "dry_run": true}); !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would protect it"}) {
		t.Errorf("a dry run = %v", dry)
	}
	if pulled := s.Call(t, "storage_download", map[string]any{"storage": "local", "oci": "docker.io/library/alpine:3.21", "filename": "alpine.tar", "dry_run": true}); !slices.Equal(acctest.Strs(t, pulled["changes"], "changes"), []string{"would pull docker.io/library/alpine:3.21 to local on pve1"}) {
		t.Errorf("a dry run of a pull = %v", pulled)
	}
	if kept := s.Call(t, "backup_prune", map[string]any{"storage": "local", "keep": "keep-last=1"}); kept["note"] != "nothing would go: every backup is kept" {
		t.Errorf("pruning with every backup kept = %v", kept)
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}

	running := s.Call(t, "storage_download", map[string]any{"storage": "local", "url": "https://example.net/big.iso", "wait": 1})
	if running["volid"] != nil || !strings.Contains(acctest.Str(running["note"]), "still running") {
		t.Errorf("a download still running = %v", running)
	}
}

// A size is said in the largest unit it is one of, and a file to download is taken by its name for an installer, a template or a disk to import.
func TestSizesAndDownloadsAreNamed(t *testing.T) {
	t.Parallel()

	for n, want := range map[int64]string{512: "512 bytes", 1536: "1.5 KiB", 8 << 30: "8.0 GiB", 3 << 40: "3.0 TiB"} {
		if got := bytesOf(n); got != want {
			t.Errorf("bytesOf(%d) = %q, want %q", n, got, want)
		}
	}
	for file, want := range map[string]string{"debian-13.iso": "iso", "cloud.img": "iso", "debian-13-standard.tar.zst": "vztmpl", "disk.qcow2": "import"} {
		if got := contentOf(file); got != want {
			t.Errorf("contentOf(%q) = %q, want %q", file, got, want)
		}
	}
}

// A backup server, a backup job read by id, and a backup made now are refused what PVE would refuse, saying what is missing.
func TestBackupsAreRefusedWhatPVEWouldRefuse(t *testing.T) {
	t.Parallel()

	s := session(t, cluster(t), everything)
	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"storage_add_pbs", pbsArgs(t, map[string]any{"server": " "}), "server is required"},
		{"storage_add_pbs", pbsArgs(t, map[string]any{"datastore": " "}), "datastore is required"},
		{"storage_add_pbs", pbsArgs(t, map[string]any{"port": 70000}), "70000 is not a port"},
		{"storage_add_pbs", pbsArgs(t, map[string]any{"secret_file": t.TempDir()}), "is not a file holding an API token's secret"},
		{"backup_job_get", map[string]any{"id": " "}, "id is required"},
		{"backup_run", map[string]any{"guest": "web", "storage": "pbs1", "mode": "fast"}, `mode "fast": want snapshot, suspend or stop`},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}
}

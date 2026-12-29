package tools

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// pbsSecret is a made-up secret of a made-up Proxmox Backup Server token.
const pbsSecret = "9f8e7d6c-5b4a-3c2d-1e0f-a1b2c3d4e5f6" //nolint:gosec // G101: made up, and no real token's

// secretFile is a file holding the made-up secret, as pbs-mcp writes one, readable by its owner alone unless told otherwise.
func secretFile(t *testing.T, mode os.FileMode) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "pbs2.secret")
	if err := os.WriteFile(path, []byte(pbsSecret+"\n"), mode); err != nil {
		t.Fatal(err)
	}

	return path
}

// notASecret is a file that holds something other than a token's secret, such as a key, which is not read into any answer.
func notASecret(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(path, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nmade-up\n-----END OPENSSH PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

// pbsArgs are what adding the made-up second Proxmox Backup Server takes.
func pbsArgs(t *testing.T, more map[string]any) map[string]any {
	t.Helper()

	args := map[string]any{"name": "pbs2", "server": "192.0.2.30", "datastore": "store2", "namespace": "pve", "fingerprint": pbsFingerprint, "token": "pve@pbs!backup", "secret_file": secretFile(t, 0o600)} //nolint:gosec // G101: a made-up token's id, and no secret
	maps.Copy(args, more)

	return args
}

// A Proxmox Backup Server is added with the token's secret read from its file, sent to PVE and never answered, and read back with whether each node
// reaches it.
func TestAPBSIsAddedWithItsSecretFromAFile(t *testing.T) {
	t.Parallel()

	p := bothOnline(t)
	p.Answer("POST /storage", `{"storage":"pbs2","type":"pbs"}`)
	p.Then("POST /storage", func(pvetest.Request) {
		p.Answer("GET /storage", `[{"storage":"pbs2","type":"pbs","content":"backup","server":"192.0.2.30","datastore":"store2","namespace":"pve","fingerprint":"`+pbsFingerprint+`","username":"pve@pbs!backup","digest":"d2"}]`)
	})
	p.Answer("GET /nodes/pve1/storage/pbs2/status", `{"active":1,"enabled":1,"type":"pbs","total":100,"used":1}`)
	p.Answer("GET /nodes/pve2/storage/pbs2/status", `{"active":0,"enabled":1,"type":"pbs"}`)
	s := session(t, p, writes)
	s.Secret(pbsSecret)

	dry := s.Call(t, "storage_add_pbs", pbsArgs(t, map[string]any{"dry_run": true}))
	if !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would add the Proxmox Backup Server 192.0.2.30, datastore store2, namespace pve, as the storage pbs2, signing in as pve@pbs!backup"}) || len(p.Requests("POST /storage")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}

	got := s.Call(t, "storage_add_pbs", pbsArgs(t, nil))
	sent := p.Last("POST /storage")
	for field, want := range map[string]string{"storage": `"pbs2"`, "type": `"pbs"`, "content": `"backup"`, "server": `"192.0.2.30"`, "datastore": `"store2"`, "namespace": `"pve"`, "fingerprint": `"` + pbsFingerprint + `"`, "username": `"pve@pbs!backup"`, "password": `"` + pbsSecret + `"`} {
		if sent.Sent(field) != want {
			t.Errorf("adding it sent %s as %s, want %s", field, sent.Sent(field), want)
		}
	}
	storage := acctest.Object(t, got["storage"], "storage")
	if storage["storage"] != "pbs2" || storage["datastore"] != "store2" || !strings.Contains(acctest.Str(got["note"]), "pve2 cannot reach it yet") {
		t.Errorf("adding it = %v", got)
	}
	if report := s.LeakReport(); report != "" {
		t.Error(report)
	}

	if again := s.Call(t, "storage_add_pbs", pbsArgs(t, nil)); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") || len(p.Requests("POST /storage")) != 1 {
		t.Errorf("adding it again = %v", again)
	}
}

// What PVE would refuse is refused first, saying what is wrong: a token given with its secret, a fingerprint that is not one, no secret file, and a
// name another kind of storage has. A secret file others can read is taken, and said.
func TestAPBSThatWouldNotWorkIsRefusedFirst(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/config/join", joinInfo)
	s := session(t, p, writes)
	s.Secret(pbsSecret)

	for args, says := range map[string]struct {
		more map[string]any
		says string
	}{
		"secret in the token": {map[string]any{"token": "pve@pbs!backup:" + pbsSecret}, "given with its secret"},
		"no token id":         {map[string]any{"token": "backup"}, "not an API token's id"},
		"secret as the token": {map[string]any{"token": pbsSecret}, "given as its secret"},
		"secret as the file":  {map[string]any{"secret_file": pbsSecret}, "never the secret itself"},
		"short fingerprint":   {map[string]any{"fingerprint": "AB:CD"}, "not a SHA-256 fingerprint"},
		"no secret file":      {map[string]any{"secret_file": ""}, "secret_file is required"},
		"missing secret file": {map[string]any{"secret_file": filepath.Join(t.TempDir(), "none")}, "the secret file"},
		"not a secret":        {map[string]any{"secret_file": notASecret(t)}, "does not hold an API token's secret"},
		"name taken":          {map[string]any{"name": "local"}, "a storage named local already, of kind dir"},
		"bad name":            {map[string]any{"name": "PBS 2"}, "not a name PVE takes"},
	} {
		if msg := s.CallErr(t, "storage_add_pbs", pbsArgs(t, says.more)); !strings.Contains(msg, says.says) {
			t.Errorf("%s = %q, want it to say %q", args, msg, says.says)
		}
	}
	if len(p.Requests("POST /storage")) != 0 {
		t.Errorf("a storage that would not work was added: %v", p.Calls())
	}

	if dry := s.Call(t, "storage_add_pbs", pbsArgs(t, map[string]any{"secret_file": secretFile(t, 0o644), "dry_run": true})); !acctest.BoolOf(dry["dry_run"]) {
		t.Errorf("a dry run with an open secret file = %v", dry)
	}
	if report := s.LeakReport(); report != "" {
		t.Error(report)
	}
}

// A storage is taken out only with confirm; without it the answer says what would go: the jobs that write to it and the guests' disks it holds.
func TestRemovingAStorageSaysWhatWouldGo(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/storage/local-lvm/content", `[{"volid":"local-lvm:vm-100-disk-0","content":"images","vmid":100,"format":"raw","size":10},{"volid":"local-lvm:subvol-101-disk-0","content":"rootdir","vmid":101,"format":"subvol","size":10}]`)
	p.Answer("DELETE /storage/pbs1", `null`)
	s := session(t, p, everything)

	asked := s.Call(t, "storage_remove", map[string]any{"storage": "pbs1"})
	if goes := acctest.Strs(t, asked["would_go"], "would_go"); !acctest.IsBool(asked["removed"], false) || len(goes) != 2 || !strings.Contains(goes[1], "backup job nightly writes to it") || len(p.Requests("DELETE /storage/pbs1")) != 0 {
		t.Errorf("without confirm = %v", asked)
	}
	disks := s.Call(t, "storage_remove", map[string]any{"storage": "local-lvm"})
	if goes := acctest.Strs(t, disks["would_go"], "would_go"); len(goes) != 3 || !strings.Contains(goes[1], "guest 100's disk local-lvm:vm-100-disk-0") || !strings.Contains(goes[2], "guest 101's disk") {
		t.Errorf("a storage of guests' disks = %v", disks)
	}

	if got := s.Call(t, "storage_remove", map[string]any{"storage": "pbs1", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("with confirm = %v", got)
	}
	p.Last("DELETE /storage/pbs1")
	if msg := s.CallErr(t, "storage_remove", map[string]any{"storage": "none"}); !strings.Contains(msg, "no storage \"none\"") {
		t.Errorf("a storage there is not = %q", msg)
	}
}

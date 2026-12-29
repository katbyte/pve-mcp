//go:build acceptance

package tools_test

import (
	"bytes"
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// pbsUser is who the nodes back up as on the backup server: made by pbs-mcp, with no password, so it signs in only by its tokens.
const pbsUser = "pve@pbs"

// The Proxmox Backup Server beside the nodes is added as a storage as an operator would, with both servers: pbs-mcp makes a token that may only back
// up into the namespace and writes its secret to a file, and storage_add_pbs adds the server with what pbs-mcp answered. Both nodes reach it, db is
// backed up to it, and its backup is named as the backup server names it. The storage is taken out at the end, and the token removed, which leaves
// the backup on the server.
//
//nolint:paralleltest // see reads_test.go
func TestABackupServerIsAddedAndBackedUpTo(t *testing.T) {
	pbs := pbsMCP(t)

	// a token of a name its user has already is refused, so each run makes one of its own, and removes it
	name := "lab-" + strconv.FormatInt(time.Now().Unix(), 36)
	file := filepath.Join(t.TempDir(), "pbs.secret")
	made := pbs.Call(t, "backup_token_create", map[string]any{"datastore": layout.PBSDatastore, "namespace": layout.PBSNamespace, "user": pbsUser, "name": name, "comment": "the cluster lab, from pve-mcp's live tests", "secret_file": file})
	t.Cleanup(func() {
		_, _ = pbs.Invoke("token_delete", map[string]any{"user": pbsUser, "name": name, "confirm": true})
	})
	if made["token"] != pbsUser+"!"+name || made["secret_file"] != file || made["secret"] != nil || !strings.EqualFold(acctest.Str(made["fingerprint"]), test.pbs.fingerprint) || made["namespace"] != layout.PBSNamespace {
		t.Fatalf("pbs-mcp's backup_token_create = %v", made)
	}
	secret, err := os.ReadFile(file) //nolint:gosec // G304: the file this test named, in its own folder
	if err != nil {
		t.Fatal(err)
	}
	suite.Secret(strings.TrimSpace(string(secret)))
	pbs.Secret(strings.TrimSpace(string(secret)))

	// pbs-mcp answers the server as this machine reaches it, and the nodes reach this machine at another address
	port, err := strconv.Atoi(acctest.Str(made["port"]))
	if err != nil {
		t.Fatalf("pbs-mcp answered the port %v: %v", made["port"], err)
	}
	args := map[string]any{
		"name": layout.PBSStorage, "server": test.pbs.server, "port": port, "datastore": made["datastore"], "namespace": made["namespace"],
		"fingerprint": made["fingerprint"], "token": made["token"], "secret_file": file,
	}

	dry := suite.Call(t, "storage_add_pbs", with(args, "dry_run", true))
	if changes := acctest.Strs(t, dry["changes"], "changes"); len(changes) != 1 || !strings.HasPrefix(changes[0], "would add the Proxmox Backup Server "+test.pbs.server+":"+test.pbs.port) || dry["storage"] != nil {
		t.Errorf("a dry run = %v", dry)
	}
	added := suite.Call(t, "storage_add_pbs", args)
	s := acctest.Object(t, added["storage"], "storage")
	if s["type"] != "pbs" || s["datastore"] != layout.PBSDatastore || s["namespace"] != layout.PBSNamespace || added["note"] != nil {
		t.Fatalf("adding the backup server = %v", added)
	}
	if again := suite.Call(t, "storage_add_pbs", args); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") {
		t.Errorf("adding it again = %v", again)
	}

	ran := suite.Call(t, "backup_run", map[string]any{"guest": layout.DBName, "storage": layout.PBSStorage, "mode": "stop", "notes": "to the backup server", "wait": 600})
	if task := acctest.Object(t, ran["task"], "task"); !acctest.BoolOf(task["ok"]) || task["worker_id"] != strconv.Itoa(layout.DB) {
		t.Fatalf("backing up to the backup server = %v", ran)
	}
	got := suite.Call(t, "guest_backups", map[string]any{"guest": layout.DBName})
	on := slices.DeleteFunc(acctest.Rows(t, got["backups"], "backups"), func(b map[string]any) bool { return b["storage"] != layout.PBSStorage })
	if len(on) == 0 || on[0]["backup_type"] != "ct" || on[0]["backup_id"] != strconv.Itoa(layout.DB) || on[0]["datastore"] != layout.PBSDatastore || on[0]["namespace"] != layout.PBSNamespace || on[0]["notes"] != "to the backup server" {
		t.Errorf("db's backups on the backup server = %v, of all it has: %v; the storages: %v", on, got["backups"], suite.Call(t, "storage_list", nil)["storages"])
	}

	asked := suite.Call(t, "storage_remove", map[string]any{"storage": layout.PBSStorage})
	if goes := acctest.Strs(t, asked["would_go"], "would_go"); !acctest.IsBool(asked["removed"], false) || len(goes) != 1 || !strings.Contains(goes[0], "what it holds stays where it is") {
		t.Errorf("taking it out without confirm = %v", asked)
	}
	if removed := suite.Call(t, "storage_remove", map[string]any{"storage": layout.PBSStorage, "confirm": true}); !acctest.BoolOf(removed["removed"]) {
		t.Errorf("taking it out = %v", removed)
	}
	if left := rowsBy(t, suite.Call(t, "storage_list", nil)["storages"], "storage"); left[layout.PBSStorage] != nil {
		t.Errorf("the storage is still listed: %v", left[layout.PBSStorage])
	}

	if gone := pbs.Call(t, "token_delete", map[string]any{"user": pbsUser, "name": name, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("pbs-mcp's token_delete = %v", gone)
	}
	if report := pbs.LeakReport(); report != "" {
		t.Error(report)
	}
}

// pbsMCP is a client session to pbs-mcp, built from where the test environment found it and run over stdio as an MCP client runs it, signed in to
// the backup server with the token its test environment made, and loading the tools that make tokens.
func pbsMCP(t *testing.T) *acctest.Suite {
	t.Helper()

	bin := filepath.Join(t.TempDir(), "pbs-mcp")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".") //nolint:gosec // G204: go itself, building into the test's own folder
	build.Dir = test.pbs.repo
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building pbs-mcp in %s: %v\n%s", test.pbs.repo, err, out)
	}

	// the session outlives the test's own context, so the token can still be removed once the test is over
	ctx := context.WithoutCancel(t.Context())
	var said bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "serve") //nolint:gosec // G204: the binary just built
	cmd.Env = append(os.Environ(), "PBS_SERVER="+test.pbs.address, "PBS_TOKEN="+test.pbs.token, "PBS_FINGERPRINT="+test.pbs.fingerprint, "PBS_ENABLE_WRITE=true", "PBS_ENABLE_DELETE=true", "PBS_TOOLSETS=access")
	cmd.Stderr = &said
	session, err := mcp.NewClient(&mcp.Implementation{Name: "pve-mcp-acceptance", Version: "test"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("starting pbs-mcp: %v\n%s", err, said.String())
	}
	t.Cleanup(func() {
		_ = session.Close()
		if t.Failed() {
			t.Logf("pbs-mcp said:\n%s", said.String())
		}
	})

	pbs := acctest.Over(ctx, session)
	_, secret, _ := strings.Cut(test.pbs.token, ":")
	pbs.Secret(secret)

	return pbs
}

// with is a tool's arguments with one more.
func with(args map[string]any, name string, value any) map[string]any {
	out := map[string]any{name: value}
	maps.Copy(out, args)

	return out
}

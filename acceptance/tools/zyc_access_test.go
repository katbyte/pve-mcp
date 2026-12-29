//go:build acceptance

package tools_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// secretFile is a file holding a secret on one line, readable by its owner alone, with the secret given to the suite so no answer may show it.
func secretFile(t *testing.T, secret string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	suite.Secret(secret)

	return path
}

// written is what a tool wrote to a secret file, which must be readable by its owner alone, with each line given to the suite as a secret.
func written(t *testing.T, path string) []string {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the secret file %s: %v, mode %v", path, err, info.Mode())
	}
	text, err := os.ReadFile(path) //nolint:gosec // G304: the test's own temporary file
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(text))
	for _, l := range lines {
		suite.Secret(l)
	}

	return lines
}

// A user is made in a group with a password, given a token, a role on part of the cluster, recovery keys and a new password, changed, and removed
// with all of it; nothing secret is ever answered.
//
//nolint:paralleltest // the tests share one PVE
func TestAUserIsMadeGivenRolesAndRemoved(t *testing.T) {
	const user, group, role = "carol@pve", "lab-ops", "LabWatch"
	removeLater(t, "group_delete", map[string]any{"group": group, "confirm": true}, "there is no group")
	removeLater(t, "role_delete", map[string]any{"role": role, "confirm": true}, "there is no role")
	removeLater(t, "user_delete", map[string]any{"user": user, "confirm": true}, "there is no user")

	if users := acctest.Rows(t, suite.Call(t, "user_list", nil)["users"], "users"); !slices.ContainsFunc(users, func(u map[string]any) bool { return u["user"] == layout.Root }) {
		t.Fatalf("user_list = %v, want root@pam", users)
	}

	suite.Call(t, "group_create", map[string]any{"group": group, "comment": "made by the live tests"})
	if groups := acctest.Rows(t, suite.Call(t, "group_list", nil)["groups"], "groups"); !slices.ContainsFunc(groups, func(g map[string]any) bool { return g["group"] == group }) {
		t.Errorf("group_list = %v, want %s", groups, group)
	}
	made := suite.Call(t, "user_create", map[string]any{"user": user, "password_file": secretFile(t, "first-lab-passphrase-41"), "groups": []any{group}, "expires": "2030-01-01", "email": "carol@example.net"})
	if u := acctest.Object(t, made["user"], "user"); u["expires"] != "2030-01-01" || !slices.Equal(acctest.Strs(t, u["groups"], "groups"), []string{group}) {
		t.Fatalf("user_create = %v", made)
	}

	if out := suite.Call(t, "user_update", map[string]any{"user": user, "groups": []any{}, "email": "", "first_name": "Carol"}); len(acctest.Strs(t, acctest.Object(t, out["user"], "user")["groups"], "groups")) != 0 || acctest.Object(t, out["user"], "user")["email"] != nil {
		t.Errorf("taking carol out of every group and her email away = %v", out)
	}
	if out := suite.Call(t, "group_update", map[string]any{"group": group, "add_users": []any{user}}); !slices.Equal(acctest.Strs(t, acctest.Object(t, out["group"], "group")["users"], "users"), []string{user}) {
		t.Errorf("group_update = %v", out)
	}
	suite.Call(t, "user_password", map[string]any{"user": user, "password_file": secretFile(t, "second-lab-passphrase-42")})

	secret := filepath.Join(t.TempDir(), "carol-ci")
	token := suite.Call(t, "token_create", map[string]any{"user": user, "token": "ci", "secret_file": secret, "comment": "builds"})
	first := written(t, secret)
	if len(first) != 1 || acctest.Object(t, token["token"], "token")["token"] != user+"!ci" {
		t.Fatalf("token_create = %v, wrote %d lines", token, len(first))
	}
	renewed := filepath.Join(t.TempDir(), "carol-ci-2")
	suite.Call(t, "token_update", map[string]any{"user": user, "token": "ci", "separate": true, "comment": "", "new_secret_file": renewed})
	if again := written(t, renewed); len(again) != 1 || again[0] == first[0] {
		t.Error("a new secret is the old one")
	}

	suite.Call(t, "role_create", map[string]any{"role": role, "privileges": []any{"VM.Audit"}})
	if out := suite.Call(t, "role_update", map[string]any{"role": role, "add": []any{"Sys.Audit"}}); !slices.Equal(acctest.Strs(t, acctest.Object(t, out["role"], "role")["privileges"], "privileges"), []string{"Sys.Audit", "VM.Audit"}) {
		t.Errorf("role_update = %v", out)
	}
	if roles := acctest.Rows(t, suite.Call(t, "role_list", nil)["roles"], "roles"); !slices.ContainsFunc(roles, func(r map[string]any) bool { return r["role"] == "Administrator" && acctest.BoolOf(r["built_in"]) }) {
		t.Errorf("role_list = %v, want Administrator among those PVE comes with", roles)
	}
	grant := map[string]any{"path": "/vms", "roles": []any{role}, "groups": []any{group}, "tokens": []any{user + "!ci"}}
	suite.Call(t, "acl_grant", grant)
	if again := suite.Call(t, "acl_grant", grant); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") {
		t.Errorf("giving it again = %v", again)
	}
	if entries := acctest.Rows(t, suite.Call(t, "acl_list", map[string]any{"path": "/vms"})["entries"], "entries"); len(entries) != 2 {
		t.Errorf("acl_list on /vms = %v", entries)
	}
	if asked := suite.Call(t, "acl_revoke", grant); len(acctest.Strs(t, asked["would_go"], "would_go")) != 2 || acctest.BoolOf(asked["removed"]) {
		t.Errorf("acl_revoke without confirm = %v", asked)
	}
	if gone := suite.Call(t, "acl_revoke", with(grant, "confirm", true)); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("acl_revoke = %v", gone)
	}

	keys := filepath.Join(t.TempDir(), "carol-keys")
	added := suite.Call(t, "tfa_add", map[string]any{"user": user, "keys_file": keys, "description": "spare"})
	if lines := written(t, keys); len(lines) < 4 || added["id"] == nil {
		t.Errorf("tfa_add = %v, wrote %d keys", added, len(lines))
	}
	factors := acctest.Rows(t, suite.Call(t, "tfa_list", nil)["factors"], "factors")
	i := slices.IndexFunc(factors, func(f map[string]any) bool { return f["user"] == user })
	if i < 0 || factors[i]["type"] != "recovery" {
		t.Fatalf("tfa_list = %v", factors)
	}
	if gone := suite.Call(t, "tfa_delete", map[string]any{"user": user, "id": factors[i]["id"], "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("tfa_delete = %v", gone)
	}

	for _, step := range []struct {
		tool string
		args map[string]any
	}{
		{"token_delete", map[string]any{"user": user, "token": "ci", "confirm": true}},
		{"user_delete", map[string]any{"user": user, "confirm": true}},
		{"role_delete", map[string]any{"role": role, "confirm": true}},
		{"group_delete", map[string]any{"group": group, "confirm": true}},
	} {
		if gone := suite.Call(t, step.tool, step.args); !acctest.BoolOf(gone["removed"]) {
			t.Errorf("%s = %v", step.tool, gone)
		}
	}
}

// A directory realm is added with its bind password from a file, changed, told to bring its users in, which fails for want of a server, and removed.
//
//nolint:paralleltest // the tests share one PVE
func TestARealmIsAddedSyncedAndRemoved(t *testing.T) {
	const realm = "corp"
	removeLater(t, "realm_delete", map[string]any{"realm": realm, "confirm": true}, "there is no realm")

	made := suite.Call(t, "realm_create", map[string]any{"realm": realm, "type": "ldap", "settings": map[string]any{"server1": "192.0.2.30", "base_dn": "dc=example,dc=net", "user_attr": "uid", "bind_dn": "cn=pve,dc=example,dc=net"}, "password_file": secretFile(t, "bind-lab-passphrase-43")})
	if r := acctest.Object(t, made["realm"], "realm"); r["type"] != "ldap" || acctest.Object(t, r["settings"], "settings")["server1"] != "192.0.2.30" {
		t.Fatalf("realm_create = %v", made)
	}
	if out := suite.Call(t, "realm_update", map[string]any{"realm": realm, "settings": map[string]any{"comment": "the lab's directory"}}); acctest.Object(t, out["realm"], "realm")["comment"] != "the lab's directory" {
		t.Errorf("realm_update = %v", out)
	}
	if realms := acctest.Rows(t, suite.Call(t, "realm_list", nil)["realms"], "realms"); len(realms) != 3 {
		t.Errorf("realm_list = %v, want pam, pve and corp", realms)
	}

	synced := suite.Call(t, "realm_sync", map[string]any{"realm": realm, "dry_run": true, "wait": -1})
	task := acctest.Object(t, synced["task"], "task")
	if task["upid"] == nil || !strings.HasPrefix(acctest.Str(task["type"]), "auth-realm-sync") {
		t.Errorf("realm_sync = %v", synced)
	}

	const job = "nightly-corp"
	removeLater(t, "realm_sync_job_delete", map[string]any{"id": job, "confirm": true}, "there is no realm sync job")
	made = suite.Call(t, "realm_sync_job_create", map[string]any{"id": job, "realm": realm, "schedule": "daily", "scope": "users", "remove_vanished": []any{"acl", "entry"}, "disabled": true})
	if j := acctest.Object(t, made["job"], "job"); j["realm"] != realm || acctest.BoolOf(j["enabled"]) {
		t.Errorf("realm_sync_job_create = %v", made)
	}
	if out := suite.Call(t, "realm_sync_job_update", map[string]any{"id": job, "settings": map[string]any{"schedule": "sun 04:00"}}); acctest.Object(t, out["job"], "job")["schedule"] != "sun 04:00" {
		t.Errorf("realm_sync_job_update = %v", out)
	}
	if jobs := acctest.Rows(t, suite.Call(t, "realm_sync_job_list", nil)["jobs"], "jobs"); len(jobs) != 1 {
		t.Errorf("realm_sync_job_list = %v", jobs)
	}
	if gone := suite.Call(t, "realm_sync_job_delete", map[string]any{"id": job, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("realm_sync_job_delete = %v", gone)
	}

	if gone := suite.Call(t, "realm_delete", map[string]any{"realm": realm, "confirm": true}); !acctest.BoolOf(gone["removed"]) {
		t.Errorf("realm_delete = %v", gone)
	}
}

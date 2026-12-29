package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// accessCluster is the canned cluster with a user alice in the group ops, her token ci, two roles, a directory realm and her recovery keys.
func accessCluster(t *testing.T) *pvetest.Server {
	t.Helper()

	expireSeconds := time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC).Unix()
	p := cluster(t)
	p.Answer("GET /access/users", `[
		{"userid":"root@pam","enable":1,"expire":0,"tokens":[{"tokenid":"mcp","privsep":0}]},
		{"userid":"alice@pve","enable":1,"expire":`+itoa(expireSeconds)+`,"firstname":"Alice","lastname":"Ng","email":"alice@example.net","groups":"ops","tokens":[{"tokenid":"ci","privsep":1,"comment":"builds"}]}]`)
	p.Answer("GET /access/users/alice@pve", `{"enable":1,"expire":`+itoa(expireSeconds)+`,"firstname":"Alice","lastname":"Ng","email":"alice@example.net","groups":["ops"]}`)
	p.Answer("GET /access/users/alice@pve/token/ci", `{"privsep":1,"comment":"builds","expire":0}`)
	p.Answer("GET /access/acl", `[
		{"path":"/","roleid":"PVEAuditor","type":"user","ugid":"alice@pve","propagate":1},
		{"path":"/vms/100","roleid":"Backup","type":"group","ugid":"ops","propagate":1},
		{"path":"/","roleid":"PVEAuditor","type":"token","ugid":"alice@pve!ci","propagate":0}]`)
	p.Answer("GET /access/groups", `[{"groupid":"ops","comment":"operators","users":"alice@pve"}]`)
	p.Answer("GET /access/roles", `[{"roleid":"Administrator","privs":"Sys.Audit,VM.Audit","special":1},{"roleid":"Backup","privs":"VM.Backup,Datastore.AllocateSpace","special":0}]`)
	p.Answer("GET /access/domains", `[{"realm":"pam","type":"pam"},{"realm":"pve","type":"pve"},{"realm":"corp","type":"ldap","comment":"staff"}]`)
	p.Answer("GET /access/domains/pam", `{"type":"pam","digest":"p1"}`)
	p.Answer("GET /access/domains/pve", `{"type":"pve","default":1,"digest":"p1"}`)
	p.Answer("GET /access/domains/corp", `{"type":"ldap","server1":"192.0.2.30","base_dn":"dc=example,dc=net","user_attr":"uid","comment":"staff","digest":"r1"}`)
	p.Answer("GET /access/tfa", `[{"userid":"alice@pve","entries":[{"id":"recovery","type":"recovery","description":"spare","created":`+itoa(ago(time.Hour))+`,"enable":1}]}]`)

	return p
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

// secretIn is a file holding a secret on one line, readable by its owner alone.
func secretIn(t *testing.T, secret string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

// Users are listed with their groups, tokens and expiry, and made, changed and removed, with what goes said first.
func TestUsersAreListedMadeChangedAndRemoved(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	for _, call := range []string{"POST /access/users", "PUT /access/users/alice@pve", "DELETE /access/users/alice@pve"} {
		p.Answer(call, `null`)
	}
	p.Then("POST /access/users", func(pvetest.Request) {
		p.Answer("GET /access/users", `[{"userid":"alice@pve","enable":1,"groups":"ops","tokens":[{"tokenid":"ci","privsep":1}]},{"userid":"bob@pve","enable":0,"groups":"ops"}]`)
	})
	s := session(t, p, everything)

	listed := acctest.Rows(t, s.Call(t, "user_list", nil)["users"], "users")
	if len(listed) != 2 || listed[0]["user"] != "alice@pve" || listed[0]["name"] != "Alice Ng" || listed[0]["expires"] != "2027-01-31" || !slices.Equal(acctest.Strs(t, listed[0]["groups"], "groups"), []string{"ops"}) {
		t.Fatalf("user_list = %v", listed)
	}
	if token := acctest.Rows(t, listed[0]["tokens"], "tokens")[0]; token["token"] != "alice@pve!ci" || !acctest.BoolOf(token["separate"]) {
		t.Errorf("alice's token = %v", token)
	}

	made := s.Call(t, "user_create", map[string]any{"user": "bob@pve", "password_file": secretIn(t, "hunter2"), "groups": []any{"ops"}, "expires": "2027-06-30", "enabled": false})
	sent := sentAs(p.Last("POST /access/users"), "userid", "password", "groups", "expire", "enable")
	if sent["userid"] != `"bob@pve"` || sent["password"] != `"hunter2"` || sent["groups"] != `"ops"` || sent["expire"] != `"1814313600"` || sent["enable"] != `"0"` {
		t.Errorf("user_create sent %v", sent)
	}
	if text, _ := json.Marshal(made); strings.Contains(string(text), "hunter2") {
		t.Errorf("user_create answered the password: %s", text)
	}
	if again := s.Call(t, "user_create", map[string]any{"user": "alice@pve"}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") {
		t.Errorf("a user there already = %v", again)
	}
	if msg := s.CallErr(t, "user_create", map[string]any{"user": "bob"}); !strings.Contains(msg, "name@realm") {
		t.Errorf("a user with no realm = %q", msg)
	}

	changed := s.Call(t, "user_update", map[string]any{"user": "alice@pve", "email": "", "groups": []any{}, "first_name": "Alice", "expires": "never"})
	if sent := sentAs(p.Last("PUT /access/users/alice@pve"), "email", "groups", "firstname", "expire"); sent["email"] != `""` || sent["groups"] != `""` || sent["firstname"] != "" || sent["expire"] != `"0"` {
		t.Errorf("user_update sent %v", sent)
	}
	if changes := acctest.Strs(t, changed["changes"], "changes"); len(changes) != 3 || !slices.Contains(changes, "emptied email, which was alice@example.net") {
		t.Errorf("user_update changes = %v", changes)
	}

	asked := s.Call(t, "user_delete", map[string]any{"user": "alice@pve"})
	if goes := acctest.Strs(t, asked["would_go"], "would_go"); len(goes) != 4 || !strings.Contains(goes[1], "alice@pve!ci") || !strings.Contains(goes[3], "PVEAuditor on /") {
		t.Errorf("without confirm = %v", asked)
	}
	if got := s.Call(t, "user_delete", map[string]any{"user": "alice@pve", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("user_delete = %v", got)
	}
	if msg := s.CallErr(t, "user_delete", map[string]any{"user": "root@pam", "confirm": true}); !strings.Contains(msg, "never removed") {
		t.Errorf("removing root = %q", msg)
	}
}

// A token's secret goes to a new file only its owner can read, never into the answer, and a file there already is never written over.
func TestATokensSecretIsWrittenToAFileAndNeverAnswered(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	p.Answer("POST /access/users/alice@pve/token/deploy", `{"full-tokenid":"alice@pve!deploy","info":{"privsep":1},"value":"0b4c9f1e-secret"}`)
	p.Answer("PUT /access/users/alice@pve/token/ci", `{"value":"9e2a-new-secret"}`)
	p.Answer("DELETE /access/users/alice@pve/token/ci", `null`)
	s := session(t, p, everything)

	file := filepath.Join(t.TempDir(), "deploy.secret")
	made := s.Call(t, "token_create", map[string]any{"user": "alice@pve", "token": "deploy", "secret_file": file, "expires": "2027-01-31"})
	text, _ := json.Marshal(made)
	written, err := os.ReadFile(file) //nolint:gosec // G304: the test's own temporary file
	info, _ := os.Stat(file)
	if err != nil || string(written) != "0b4c9f1e-secret\n" || info.Mode().Perm() != 0o600 || strings.Contains(string(text), "0b4c9f1e") || made["secret_file"] != file {
		t.Errorf("token_create = %s, wrote %q (%v)", text, written, err)
	}
	if sent := sentAs(p.Last("POST /access/users/alice@pve/token/deploy"), "privsep", "expire"); sent["privsep"] != `"1"` || sent["expire"] != `"1801353600"` {
		t.Errorf("token_create sent %v", sent)
	}
	if msg := s.CallErr(t, "token_create", map[string]any{"user": "alice@pve", "token": "other", "secret_file": file}); !strings.Contains(msg, "never writes over a file") {
		t.Errorf("a secret file there already = %q", msg)
	}

	renewed := filepath.Join(t.TempDir(), "ci.secret")
	got := s.Call(t, "token_update", map[string]any{"user": "alice@pve", "token": "ci", "comment": "builds", "new_secret_file": renewed})
	if written, _ := os.ReadFile(renewed); string(written) != "9e2a-new-secret\n" || p.Last("PUT /access/users/alice@pve/token/ci").Sent("regenerate") != `"1"` || len(acctest.Strs(t, got["changes"], "changes")) != 1 { //nolint:gosec // G304: the test's own temporary file
		t.Errorf("token_update = %v, wrote %q", got, written)
	}

	if asked := s.Call(t, "token_delete", map[string]any{"user": "alice@pve", "token": "ci"}); len(acctest.Strs(t, asked["would_go"], "would_go")) != 2 {
		t.Errorf("without confirm = %v", asked)
	}
	if got := s.Call(t, "token_delete", map[string]any{"user": "alice@pve", "token": "ci", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("token_delete = %v", got)
	}
}

// A password and a second factor are changed as root signed in with its password, which PVE asks for, and recovery keys go to a file.
func TestPasswordsAndSecondFactorsAreChangedAsRoot(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	loginAnswered(p)
	p.Answer("PUT /access/password", `null`)
	p.Answer("POST /access/tfa/alice@pve", `{"id":"recovery","recovery":["aaaa-bbbb","cccc-dddd"]}`)
	p.Answer("DELETE /access/tfa/alice@pve/recovery", `null`)
	s := session(t, p, asRoot(t, p))

	got := s.Call(t, "user_password", map[string]any{"user": "alice@pve", "password_file": secretIn(t, "s3cret")})
	if sent := sentAs(p.Last("PUT /access/password"), "userid", "password"); sent["userid"] != `"alice@pve"` || sent["password"] != `"s3cret"` || len(acctest.Strs(t, got["changes"], "changes")) != 1 {
		t.Errorf("user_password sent %v, answered %v", sent, got)
	}

	keys := filepath.Join(t.TempDir(), "keys")
	added := s.Call(t, "tfa_add", map[string]any{"user": "alice@pve", "keys_file": keys})
	if written, _ := os.ReadFile(keys); string(written) != "aaaa-bbbb\ncccc-dddd\n" || added["id"] != "recovery" || strings.Contains(acctest.Str(added["changes"]), "aaaa") { //nolint:gosec // G304: the test's own temporary file
		t.Errorf("tfa_add = %v, wrote %q", added, written)
	}

	if factors := acctest.Rows(t, s.Call(t, "tfa_list", nil)["factors"], "factors"); len(factors) != 1 || factors[0]["type"] != "recovery" || !acctest.BoolOf(factors[0]["enabled"]) {
		t.Errorf("tfa_list = %v", factors)
	}
	if asked := s.Call(t, "tfa_delete", map[string]any{"user": "alice@pve", "id": "recovery"}); len(acctest.Strs(t, asked["would_go"], "would_go")) != 2 {
		t.Errorf("without confirm = %v", asked)
	}
	if got := s.Call(t, "tfa_delete", map[string]any{"user": "alice@pve", "id": "recovery", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("tfa_delete = %v", got)
	}
}

// Without root's password, a password change is refused before anything is sent, saying how to give it.
func TestAPasswordChangeNeedsRoot(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	s := session(t, p, everything)

	if msg := s.CallErr(t, "user_password", map[string]any{"user": "alice@pve", "password_file": secretIn(t, "s3cret")}); !strings.Contains(msg, "--root-password-file") || len(p.Requests("PUT /access/password")) != 0 {
		t.Errorf("without root = %q", msg)
	}
}

// Groups are made with members, their members changed one user at a time, and removed; a member's other groups are kept.
func TestGroupsAreMadeAndTheirMembersChanged(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	p.Answer("POST /access/groups", `null`)
	p.Answer("PUT /access/groups/ops", `null`)
	p.Answer("PUT /access/users/alice@pve", `null`)
	p.Answer("DELETE /access/groups/ops", `null`)
	s := session(t, p, everything)

	if groups := acctest.Rows(t, s.Call(t, "group_list", nil)["groups"], "groups"); len(groups) != 1 || groups[0]["group"] != "ops" || !slices.Equal(acctest.Strs(t, groups[0]["users"], "users"), []string{"alice@pve"}) {
		t.Errorf("group_list = %v", groups)
	}
	s.Call(t, "group_create", map[string]any{"group": "dev", "comment": "developers", "users": []any{"alice@pve"}})
	if sent := sentAs(p.Last("POST /access/groups"), "groupid", "comment"); sent["groupid"] != `"dev"` || sent["comment"] != `"developers"` {
		t.Errorf("group_create sent %v", sent)
	}
	if p.Last("PUT /access/users/alice@pve").Sent("groups") != `"ops,dev"` {
		t.Errorf("putting alice in dev sent %s", p.Last("PUT /access/users/alice@pve").Body)
	}

	changed := s.Call(t, "group_update", map[string]any{"group": "ops", "comment": "", "remove_users": []any{"alice@pve"}})
	if p.Last("PUT /access/groups/ops").Sent("comment") != `""` || p.Last("PUT /access/users/alice@pve").Sent("groups") != `""` || len(acctest.Strs(t, changed["changes"], "changes")) != 2 {
		t.Errorf("group_update = %v", changed)
	}

	if asked := s.Call(t, "group_delete", map[string]any{"group": "ops"}); !slices.Contains(acctest.Strs(t, asked["would_go"], "would_go"), "its role Backup on /vms/100") {
		t.Errorf("without confirm = %v", asked)
	}
	if got := s.Call(t, "group_delete", map[string]any{"group": "ops", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("group_delete = %v", got)
	}
}

// Roles made here are made, changed by what they hold and removed; one PVE comes with is never changed or removed.
func TestRolesAreMadeChangedAndRemoved(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	p.Answer("POST /access/roles", `null`)
	p.Answer("PUT /access/roles/Backup", `null`)
	p.Answer("DELETE /access/roles/Backup", `null`)
	p.Then("POST /access/roles", func(pvetest.Request) {
		p.Answer("GET /access/roles", `[{"roleid":"Backup","privs":"VM.Backup,Datastore.AllocateSpace","special":0},{"roleid":"Watcher","privs":"Sys.Audit,VM.Audit"},{"roleid":"Administrator","privs":"Sys.Audit","special":1}]`)
	})
	s := session(t, p, everything)

	if roles := acctest.Rows(t, s.Call(t, "role_list", nil)["roles"], "roles"); len(roles) != 2 || roles[1]["role"] != "Backup" {
		t.Errorf("role_list = %v", roles)
	}
	s.Call(t, "role_create", map[string]any{"role": "Watcher", "privileges": []any{"VM.Audit", "Sys.Audit", "VM.Audit"}})
	if p.Last("POST /access/roles").Sent("privs") != `"Sys.Audit,VM.Audit"` {
		t.Errorf("role_create sent %s", p.Last("POST /access/roles").Body)
	}

	changed := s.Call(t, "role_update", map[string]any{"role": "Backup", "add": []any{"VM.Audit"}, "remove": []any{"Datastore.AllocateSpace"}})
	if p.Last("PUT /access/roles/Backup").Sent("privs") != `"VM.Audit,VM.Backup"` || !slices.Equal(acctest.Strs(t, changed["changes"], "changes"), []string{"gave it VM.Audit", "took Datastore.AllocateSpace from it"}) {
		t.Errorf("role_update = %v", changed)
	}
	for tool, args := range map[string]map[string]any{"role_update": {"role": "Administrator", "add": []any{"VM.Backup"}}, "role_delete": {"role": "Administrator", "confirm": true}} {
		if msg := s.CallErr(t, tool, args); !strings.Contains(msg, "PVE comes with") {
			t.Errorf("%s of a built-in role = %q", tool, msg)
		}
	}

	if asked := s.Call(t, "role_delete", map[string]any{"role": "Backup"}); !slices.Contains(acctest.Strs(t, asked["would_go"], "would_go"), "what it gave ops on /vms/100") {
		t.Errorf("without confirm = %v", asked)
	}
	if got := s.Call(t, "role_delete", map[string]any{"role": "Backup", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("role_delete = %v", got)
	}
}

// Roles are given on a path, what is given already is left alone, and taken away only with confirm.
func TestRolesAreGivenAndTakenAway(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	p.Answer("PUT /access/acl", `null`)
	s := session(t, p, everything)

	if entries := acctest.Rows(t, s.Call(t, "acl_list", map[string]any{"who": "alice@pve!ci"})["entries"], "entries"); len(entries) != 1 || entries[0]["kind"] != "token" || acctest.BoolOf(entries[0]["propagate"]) {
		t.Errorf("acl_list by who = %v", entries)
	}

	s.Call(t, "acl_grant", map[string]any{"path": "/storage/local", "roles": []any{"PVEAuditor"}, "users": []any{"alice@pve"}, "tokens": []any{"alice@pve!ci"}})
	if sent := sentAs(p.Last("PUT /access/acl"), "path", "roles", "users", "tokens", "propagate", "delete"); sent["path"] != `"/storage/local"` || sent["users"] != `"alice@pve"` || sent["tokens"] != `"alice@pve!ci"` || sent["propagate"] != `"1"` || sent["delete"] != "" {
		t.Errorf("acl_grant sent %v", sent)
	}
	if again := s.Call(t, "acl_grant", map[string]any{"path": "/", "roles": []any{"PVEAuditor"}, "users": []any{"alice@pve"}}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") || len(p.Requests("PUT /access/acl")) != 1 {
		t.Errorf("given already = %v", again)
	}
	if msg := s.CallErr(t, "acl_grant", map[string]any{"path": "vms", "roles": []any{"PVEAuditor"}, "users": []any{"alice@pve"}}); !strings.Contains(msg, "does not start with /") {
		t.Errorf("a path without / = %q", msg)
	}

	if asked := s.Call(t, "acl_revoke", map[string]any{"path": "/", "roles": []any{"PVEAuditor"}, "users": []any{"alice@pve"}}); !slices.Equal(acctest.Strs(t, asked["would_go"], "would_go"), []string{"alice@pve's PVEAuditor on /"}) {
		t.Errorf("without confirm = %v", asked)
	}
	s.Call(t, "acl_revoke", map[string]any{"path": "/", "roles": []any{"PVEAuditor"}, "users": []any{"alice@pve"}, "confirm": true})
	if p.Last("PUT /access/acl").Sent("delete") != `"1"` {
		t.Errorf("acl_revoke sent %s", p.Last("PUT /access/acl").Body)
	}
}

// Realms are listed with their settings, made with a bind password from a file, changed, brought in from their server, and removed; pam and pve
// never are.
func TestRealmsAreMadeChangedSyncedAndRemoved(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	upid := pvetest.UPID("pve1", "auth-realm-sync-test", "corp", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /access/domains", `null`)
	p.Answer("PUT /access/domains/corp", `null`)
	p.Answer("DELETE /access/domains/corp", `null`)
	p.Answer("POST /access/domains/corp/sync", `"`+upid+`"`)
	p.Then("POST /access/domains/corp/sync", func(pvetest.Request) { ended(p, upid, "auth-realm-sync-test", "corp") })
	p.Then("POST /access/domains", func(pvetest.Request) {
		p.Answer("GET /access/domains", `[{"realm":"pam","type":"pam"},{"realm":"pve","type":"pve"},{"realm":"corp","type":"ldap","comment":"staff"},{"realm":"ad1","type":"ad"}]`)
		p.Answer("GET /access/domains/ad1", `{"type":"ad","server1":"192.0.2.31","domain":"example.net","digest":"a1"}`)
	})
	s := session(t, p, everything)

	realms := acctest.Rows(t, s.Call(t, "realm_list", nil)["realms"], "realms")
	if len(realms) != 3 || realms[0]["realm"] != "corp" || acctest.Object(t, realms[0]["settings"], "settings")["server1"] != "192.0.2.30" || !acctest.BoolOf(realms[2]["default"]) {
		t.Fatalf("realm_list = %v", realms)
	}

	made := s.Call(t, "realm_create", map[string]any{"realm": "ad1", "type": "ad", "settings": map[string]any{"server1": "192.0.2.31", "domain": "example.net"}, "password_file": secretIn(t, "lab-bind-pass")})
	if sent := sentAs(p.Last("POST /access/domains"), "realm", "type", "domain", "password"); sent["type"] != `"ad"` || sent["password"] != `"lab-bind-pass"` || sent["domain"] != `"example.net"` {
		t.Errorf("realm_create sent %v", sent)
	}
	if text, _ := json.Marshal(made); strings.Contains(string(text), "lab-bind-pass") {
		t.Errorf("realm_create answered the password: %s", text)
	}
	if msg := s.CallErr(t, "realm_create", map[string]any{"realm": "x", "type": "ldap", "settings": map[string]any{"password": "lab-bind-pass"}}); !strings.Contains(msg, "a secret: put it in a file") || strings.Contains(msg, "lab-bind-pass") {
		t.Errorf("a password in settings = %q", msg)
	}

	s.Call(t, "realm_update", map[string]any{"realm": "corp", "settings": map[string]any{"comment": "staff", "default": "1"}})
	if sent := sentAs(p.Last("PUT /access/domains/corp"), "comment", "default", "digest"); sent["comment"] != "" || sent["default"] != `"1"` || sent["digest"] != `"r1"` {
		t.Errorf("realm_update sent %v", sent)
	}

	synced := s.Call(t, "realm_sync", map[string]any{"realm": "corp", "dry_run": true, "remove_vanished": []any{"acl", "entry"}})
	if sent := sentAs(p.Last("POST /access/domains/corp/sync"), "scope", "dry-run", "remove-vanished"); sent["scope"] != `"both"` || sent["dry-run"] != `"1"` || sent["remove-vanished"] != `"acl;entry"` || !acctest.BoolOf(acctest.Object(t, synced["task"], "task")["ok"]) {
		t.Errorf("realm_sync sent %v, answered %v", sent, synced)
	}
	if msg := s.CallErr(t, "realm_sync", map[string]any{"realm": "pve"}); !strings.Contains(msg, "only an LDAP or Active Directory one") {
		t.Errorf("syncing pve = %q", msg)
	}

	if msg := s.CallErr(t, "realm_delete", map[string]any{"realm": "pam", "confirm": true}); !strings.Contains(msg, "never removed") {
		t.Errorf("removing pam = %q", msg)
	}
	if got := s.Call(t, "realm_delete", map[string]any{"realm": "corp", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("realm_delete = %v", got)
	}
}

// Who may do what is refused what PVE would refuse, left alone when already as asked, and only described on a dry run or without confirm.
func TestAccessIsRefusedLeftAloneOrOnlyDescribed(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	p.Answer("GET /access/users", `[
		{"userid":"root@pam","enable":1,"expire":0,"tokens":[{"tokenid":"mcp","privsep":0}]},
		{"userid":"alice@pve","enable":1,"expire":0,"groups":"ops","tokens":[{"tokenid":"ci","privsep":1,"comment":"builds"}]},
		{"userid":"carol@corp","enable":1,"expire":0}]`)
	s := session(t, p, everything)
	unused := filepath.Join(t.TempDir(), "secret")

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"group_create", map[string]any{"group": "bad group"}, "is not a group name PVE takes"},
		{"group_update", map[string]any{"group": "nogroup", "comment": "x"}, `there is no group "nogroup"`},
		{"group_update", map[string]any{"group": "ops"}, "give a comment, or users to add or remove"},
		{"group_update", map[string]any{"group": "ops", "add_users": []any{"alice@pve"}, "remove_users": []any{"alice@pve"}}, "alice@pve is both added and removed"},
		{"group_delete", map[string]any{"group": "nogroup"}, `there is no group "nogroup"`},
		{"role_create", map[string]any{"role": "bad role", "privileges": []any{"VM.Audit"}}, "is not a role name PVE takes"},
		{"role_update", map[string]any{"role": "Backup"}, "give privileges, or some to add or remove"},
		{"role_update", map[string]any{"role": "Backup", "remove": []any{"VM.Backup", "Datastore.AllocateSpace"}}, "that leaves Backup holding nothing: role_delete removes it"},
		{"acl_grant", map[string]any{"path": "/", "roles": []any{}, "users": []any{"alice@pve"}}, "give roles, and users, groups or tokens"},
		{"realm_create", map[string]any{"realm": "local2", "type": "pam", "settings": map[string]any{}}, `type "pam" is not one made here`},
		{"realm_update", map[string]any{"realm": "corp"}, "give settings to set, remove to take away, or a password or key file"},
		{"realm_sync", map[string]any{"realm": "corp", "scope": "all"}, `scope "all" is not users, groups or both`},
		{"realm_sync", map[string]any{"realm": "corp", "remove_vanished": []any{"everything"}}, `remove_vanished "everything" is not entry, acl or properties`},
		{"user_update", map[string]any{"user": "alice@pve"}, "give something to change"},
		{"user_update", map[string]any{"user": "alice@pve", "expires": "soon"}, "soon"},
		{"token_create", map[string]any{"user": "alice@pve", "token": "deploy", "secret_file": ""}, "give secret_file"},
		{"token_create", map[string]any{"user": "alice@pve", "token": "1bad", "secret_file": unused}, "is not a token name PVE takes"},
		{"token_create", map[string]any{"user": "alice@pve", "token": "deploy", "secret_file": unused, "expires": "soon"}, "soon"},
		{"token_update", map[string]any{"user": "alice@pve", "token": "nope", "comment": "x"}, `the user alice@pve has no API token "nope"`},
		{"token_update", map[string]any{"user": "alice@pve", "token": "ci"}, "give something to change"},
		{"token_update", map[string]any{"user": "alice@pve", "token": "ci", "expires": "soon"}, "soon"},
		{"token_delete", map[string]any{"user": "alice@pve", "token": "nope"}, `the user alice@pve has no API token "nope"`},
		{"tfa_delete", map[string]any{"user": "alice@pve", "id": "nope"}, `alice@pve has no second factor "nope"`},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"group_create", map[string]any{"group": "ops", "users": []any{"alice@pve"}}, "nothing needed doing: the group ops is there already, with those users in it"},
		{"group_update", map[string]any{"group": "ops", "comment": "operators", "add_users": []any{"alice@pve"}}, "nothing needed doing: the group ops is already as asked"},
		{"role_create", map[string]any{"role": "Backup", "privileges": []any{"VM.Audit"}}, "nothing needed doing: there is a role Backup already"},
		{"role_update", map[string]any{"role": "Backup", "privileges": []any{"Datastore.AllocateSpace", "VM.Backup"}}, "nothing needed doing: the role Backup already holds just those"},
		{"acl_revoke", map[string]any{"path": "/storage/local", "roles": []any{"PVEAuditor"}, "users": []any{"alice@pve"}}, "nothing needed doing: none of that is given on /storage/local"},
		{"realm_create", map[string]any{"realm": "corp", "type": "ldap", "settings": map[string]any{}}, "nothing needed doing: there is a realm corp already"},
		{"realm_update", map[string]any{"realm": "corp", "settings": map[string]any{"comment": "staff"}}, "nothing needed doing: the realm corp is already as asked"},
		{"realm_delete", map[string]any{"realm": "corp"}, "nothing was removed: confirm removes it"},
		{"user_update", map[string]any{"user": "alice@pve", "first_name": "Alice", "unlock": true}, "its second factor is not locked"},
		{"token_create", map[string]any{"user": "alice@pve", "token": "ci", "secret_file": unused}, "nothing needed doing: alice@pve!ci is there already"},
		{"token_update", map[string]any{"user": "alice@pve", "token": "ci", "comment": "builds"}, "nothing needed doing: alice@pve!ci is already as asked"},
	} {
		if got := s.Call(t, c.tool, c.args); !strings.Contains(acctest.Str(got["note"]), c.says) {
			t.Errorf("%s %v = %v, want %q", c.tool, c.args, got, c.says)
		}
	}
	if gone := acctest.Strs(t, s.Call(t, "realm_delete", map[string]any{"realm": "corp"})["would_go"], "would_go"); !slices.Contains(gone, "signing in for its users carol@corp") {
		t.Errorf("removing corp would take = %v", gone)
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		said string
	}{
		{"group_create", map[string]any{"group": "dev", "users": []any{"alice@pve"}, "dry_run": true}, "dev"},
		{"role_create", map[string]any{"role": "Watcher", "privileges": []any{"VM.Audit"}, "dry_run": true}, "Watcher"},
		{"role_update", map[string]any{"role": "Backup", "privileges": []any{"VM.Backup"}, "dry_run": true}, "Datastore.AllocateSpace"},
		{"acl_grant", map[string]any{"path": "/storage/local", "roles": []any{"PVEAuditor"}, "groups": []any{"ops"}, "dry_run": true}, "/storage/local"},
		{"realm_create", map[string]any{"realm": "ad2", "type": "ad", "settings": map[string]any{"server1": "192.0.2.32", "domain": "example.net"}, "dry_run": true}, "ad2"},
		{"realm_update", map[string]any{"realm": "corp", "settings": map[string]any{"comment": "people"}, "dry_run": true}, "people"},
		{"user_create", map[string]any{"user": "dave@pve", "dry_run": true}, "dave@pve"},
		{"user_update", map[string]any{"user": "alice@pve", "enabled": false, "dry_run": true}, "enable"},
		{"token_create", map[string]any{"user": "alice@pve", "token": "deploy", "secret_file": unused, "dry_run": true}, "deploy"},
		{"token_update", map[string]any{"user": "alice@pve", "token": "ci", "separate": false, "dry_run": true}, "privsep"},
	} {
		got := s.Call(t, c.tool, c.args)
		if said := strings.Join(acctest.Strs(t, got["changes"], "changes"), " "); !strings.Contains(said, c.said) {
			t.Errorf("%s's dry run = %v, want %q in what it says", c.tool, got, c.said)
		}
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}

	// PVE has a dry run of its own for bringing a realm in, which says what it would do
	upid := pvetest.UPID("pve1", "auth-realm-sync-test", "corp", "root@pam!mcp", time.Now().Unix())
	p.Answer("POST /access/domains/corp/sync", `"`+upid+`"`)
	p.Then("POST /access/domains/corp/sync", func(pvetest.Request) { ended(p, upid, "auth-realm-sync-test", "corp") })
	s.Call(t, "realm_sync", map[string]any{"realm": "corp", "enable_new": false, "dry_run": true})
	if sent := sentAs(p.Last("POST /access/domains/corp/sync"), "enable-new", "dry-run"); sent["enable-new"] != `"0"` || sent["dry-run"] != `"1"` {
		t.Errorf("realm_sync sent %v", sent)
	}
}

// A locked second factor is unlocked, a token's comment changed, and a new secret or key is never written over a file that is there already.
func TestUsersAreUnlockedAndTheirSecretsKeptToNewFiles(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	p.Answer("GET /access/users", `[{"userid":"alice@pve","enable":1,"expire":0,"tfa-locked-until":`+itoa(time.Now().Add(time.Hour).Unix())+`,"tokens":[{"tokenid":"ci","privsep":1,"comment":"builds"}]}]`)
	p.Answer("PUT /access/users/alice@pve/unlock-tfa", `1`)
	p.Answer("PUT /access/users/alice@pve/token/ci", `null`)
	s := session(t, p, everything)
	there := secretIn(t, "kept")

	if dry := s.Call(t, "user_update", map[string]any{"user": "alice@pve", "unlock": true, "dry_run": true}); !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would unlock its second factor"}) {
		t.Errorf("a dry run of unlocking = %v", dry)
	}
	s.Call(t, "user_update", map[string]any{"user": "alice@pve", "unlock": true})
	if len(p.Requests("PUT /access/users/alice@pve/unlock-tfa")) != 1 || len(p.Requests("PUT /access/users/alice@pve")) != 0 {
		t.Errorf("unlocking asked %v", p.Calls())
	}

	s.Call(t, "token_update", map[string]any{"user": "alice@pve", "token": "ci", "comment": "the builds"})
	if sent := p.Last("PUT /access/users/alice@pve/token/ci").Sent("comment"); sent != `"the builds"` {
		t.Errorf("changing the comment sent %s", sent)
	}
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"token_update", map[string]any{"user": "alice@pve", "token": "ci", "new_secret_file": there}},
		{"tfa_add", map[string]any{"user": "alice@pve", "keys_file": there}},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, there+" is there already, and a secret never writes over a file") {
			t.Errorf("%s over a file there already = %q", c.tool, msg)
		}
	}
	if held, err := os.ReadFile(there); err != nil || strings.TrimSpace(string(held)) != "kept" { //nolint:gosec // G304: the test's own temporary file
		t.Errorf("the file there already now holds %q, %v", held, err)
	}
}

// A user's tokens are listed by name, and a user is not made with a password file that cannot be read.
func TestAUsersTokensAreListedInOrderAndAPasswordMustBeRead(t *testing.T) {
	t.Parallel()

	p := accessCluster(t)
	p.Answer("GET /access/users", `[{"userid":"alice@pve","enable":1,"expire":0,"tokens":[{"tokenid":"zeta","privsep":1},{"tokenid":"alpha","privsep":1}]}]`)
	s := session(t, p, everything)

	users := acctest.Rows(t, s.Call(t, "user_list", nil)["users"], "users")
	if len(users) != 1 || !slices.Equal(tokenNames(t, users[0]), []string{"alice@pve!alpha", "alice@pve!zeta"}) {
		t.Errorf("user_list = %v", users)
	}
	missing := filepath.Join(t.TempDir(), "none")
	if msg := s.CallErr(t, "user_create", map[string]any{"user": "bob@pve", "password_file": missing}); !strings.Contains(msg, missing) || len(p.Requests("POST /access/users")) != 0 {
		t.Errorf("a password file not there = %q", msg)
	}
}

// tokenNames is the names of a listed user's tokens, in the order given.
func tokenNames(t *testing.T, user map[string]any) []string {
	t.Helper()

	tokens := acctest.Rows(t, user["tokens"], "tokens")
	out := make([]string, 0, len(tokens))
	for _, k := range tokens {
		out = append(out, acctest.Str(k["token"]))
	}

	return out
}

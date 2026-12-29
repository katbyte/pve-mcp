package tools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Who may sign in to PVE: its users, their API tokens, and their second factors.

var (
	// userID is a user as PVE names one: name@realm.
	userID = regexp.MustCompile(`^[^\s:/@!]{1,60}@[A-Za-z][A-Za-z0-9.\-_]{1,31}$`)
	// tokenName is what PVE takes as an API token's own name.
	tokenName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9.\-_]{1,63}$`)
)

// userRow is a user who may sign in to PVE.
type userRow struct {
	User    string     `json:"user"              jsonschema:"its name and realm: alice@pve"`
	Enabled bool       `json:"enabled"           jsonschema:"whether it may sign in"`
	Expires string     `json:"expires,omitempty" jsonschema:"when it stops working, in UTC; none when it never does"`
	Name    string     `json:"name,omitempty"    jsonschema:"its first and last names"`
	Email   string     `json:"email,omitempty"`
	Comment string     `json:"comment,omitempty"`
	Groups  []string   `json:"groups"            jsonschema:"the groups it is in"`
	Tokens  []tokenRow `json:"tokens"            jsonschema:"the API tokens it has, which a program signs in with instead"`
	Locked  bool       `json:"locked,omitempty"  jsonschema:"its second factor is locked after too many wrong tries: user_update with unlock unlocks it"`
}

// tokenRow is an API token a program signs in with as its user.
type tokenRow struct {
	Token    string `json:"token"             jsonschema:"its full id, user@realm!name, which a program signs in with alongside its secret"`
	Separate bool   `json:"separate"          jsonschema:"it may do only what acl_grant gives it; otherwise all its user may"`
	Expires  string `json:"expires,omitempty" jsonschema:"when it stops working, in UTC; none when it never does"`
	Comment  string `json:"comment,omitempty"`
}

// expiryOf is what PVE takes for when an account or token stops working: a day as 2027-01-31, from its first moment in UTC, or never.
func expiryOf(s string) (string, error) {
	switch s = strings.TrimSpace(s); s {
	case "":
		return "", nil
	case "never":
		return "0", nil
	}
	day, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return "", fmt.Errorf("expires %q is not a day as 2027-01-31, nor never", s)
	}

	return strconv.FormatInt(day.Unix(), 10), nil
}

// expiryText is when an account or token stops working, as the day when it is a day's start, and "" for never.
func expiryText(epoch int64) string {
	if epoch == 0 {
		return ""
	}
	at := time.Unix(epoch, 0).UTC()
	if at.Equal(at.Truncate(24 * time.Hour)) {
		return at.Format(time.DateOnly)
	}

	return at.Format(time.RFC3339)
}

func userRowOf(u pve.GetAccessUsersAnswer) userRow {
	row := userRow{User: u.Userid, Enabled: bool(u.Enable), Expires: expiryText(u.Expire), Name: strings.TrimSpace(u.Firstname + " " + u.Lastname), Email: u.Email, Comment: u.Comment, Groups: splitList(u.Groups), Tokens: []tokenRow{}}
	row.Locked = bool(u.TotpLocked) || u.TfaLockedUntil > time.Now().Unix()
	for _, t := range u.Tokens {
		row.Tokens = append(row.Tokens, tokenRow{Token: u.Userid + "!" + t.Tokenid, Separate: bool(t.Privsep), Expires: expiryText(t.Expire), Comment: t.Comment})
	}
	slices.SortFunc(row.Tokens, func(a, b tokenRow) int { return strings.Compare(a.Token, b.Token) })

	return row
}

// users are the users PVE has, with their tokens, by name.
func users(ctx context.Context, r *registry) ([]userRow, error) {
	res, err := r.pve.GetAccessUsers(ctx, pve.GetAccessUsersOptions{Full: new(true)})
	if err != nil {
		return nil, fmt.Errorf("listing the users: %w", err)
	}
	rows := make([]userRow, 0, len(res.Answer))
	for _, u := range res.Answer {
		rows = append(rows, userRowOf(u))
	}
	slices.SortFunc(rows, func(a, b userRow) int { return strings.Compare(a.User, b.User) })

	return rows, nil
}

// userNamed is one user, or an error naming the users there are when there is no such user.
func userNamed(ctx context.Context, r *registry, user string) (*userRow, error) {
	all, err := users(ctx, r)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(all, func(u userRow) bool { return u.User == user }); i >= 0 {
		return &all[i], nil
	}

	return nil, missing{fmt.Errorf("there is no user %q: user_list lists them", user)}
}

// grantsOf are the roles the access control list gives one user, group or token, said as "Administrator on /".
func grantsOf(ctx context.Context, r *registry, kind, id string) ([]string, error) {
	res, err := r.pve.GetAccessAcl(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading who may do what: %w", err)
	}
	out := []string{}
	for _, a := range res.Answer {
		if a.Type == kind && a.Ugid == id {
			out = append(out, a.Roleid+" on "+a.Path)
		}
	}
	slices.Sort(out)

	return out, nil
}

// userOut is what a tool that makes or changes a user answers.
type userOut struct {
	changed
	User *userRow `json:"user,omitempty" jsonschema:"the user once made or changed; none on a dry run"`
}

func registerUserTools(r *registry) {
	type userListOut struct {
		Users []userRow `json:"users" jsonschema:"by name"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "user_list",
		Description: "List who may sign in to PVE: each user with its realm, whether it is enabled and when it expires, its groups, and the API tokens programs sign in with as it. What each may do is acl_list's.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpregistry.PageIn) (*mcp.CallToolResult, userListOut, error) {
		rows, err := users(ctx, r)
		var out userListOut
		out.Users, out.PageOut = mcpregistry.Page(rows, in)

		return nil, out, err
	})

	registerUserChanges(r)
	registerUserRemoval(r)
	registerTokenTools(r)
	registerTFATools(r)
}

func registerUserChanges(r *registry) {
	type userCreateIn struct {
		User         string   `json:"user"                    jsonschema:"its name and realm: alice@pve for a user PVE keeps itself, bob@pam for a Linux user the nodes have already"`
		PasswordFile string   `json:"password_file,omitempty" jsonschema:"for a user of the pve realm, a file on this machine holding its password on one line, so the password stays out of the chat"`
		Email        string   `json:"email,omitempty"`
		FirstName    string   `json:"first_name,omitempty"`
		LastName     string   `json:"last_name,omitempty"`
		Groups       []string `json:"groups,omitempty"        jsonschema:"the groups it is in, as group_list gives them"`
		Expires      string   `json:"expires,omitempty"       jsonschema:"the day it stops working, as 2027-01-31; it never does unless given"`
		Enabled      *bool    `json:"enabled,omitempty"       jsonschema:"whether it may sign in; it may unless this is false"`
		Comment      string   `json:"comment,omitempty"`
		DryRun       bool     `json:"dry_run,omitempty"       jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "user_create",
		Description: "Add a user who may sign in to PVE, with its groups and when it expires, and for the pve realm its password from a file. It may do nothing until acl_grant gives it or its groups roles. A user of that name already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in userCreateIn) (*mcp.CallToolResult, userOut, error) {
		out := userOut{Changes: []string{}, DryRun: in.DryRun}
		if !userID.MatchString(in.User) {
			return nil, out, fmt.Errorf("%q is not a user as PVE names one: name@realm, as alice@pve", in.User)
		}
		switch _, err := userNamed(ctx, r, in.User); {
		case err == nil:
			out.noted("nothing needed doing: there is a user %s already; user_update changes it", in.User)

			return nil, out, nil
		case !isMissing(err):
			return nil, out, err
		}

		send := map[string]string{"userid": in.User, "email": in.Email, "firstname": in.FirstName, "lastname": in.LastName, "comment": in.Comment, "groups": strings.Join(in.Groups, ",")}
		expire, err := expiryOf(in.Expires)
		if err != nil {
			return nil, out, err
		}
		send["expire"] = expire
		if in.Enabled != nil {
			send["enable"] = flagText(*in.Enabled)
		}
		maps.DeleteFunc(send, func(_, v string) bool { return v == "" })

		with := ""
		if in.PasswordFile != "" {
			password, note, readErr := passwordFrom(in.PasswordFile)
			if readErr != nil {
				return nil, out, readErr
			}
			send["password"], with = password, " with the password in "+in.PasswordFile
			out.noted("%s", note)
		}
		out.did("would add the user %s%s", "added the user %s%s", in.User, with)
		if in.DryRun {
			return nil, out, nil
		}

		if err := settingsCall(ctx, r.pve, http.MethodPost, "/access/users", send, nil); err != nil {
			return nil, out, fmt.Errorf("adding the user %s: %w", in.User, err)
		}
		out.noted("it may do nothing until acl_grant gives it or its groups roles")
		out.User, err = userNamed(ctx, r, in.User)

		return nil, out, err
	})

	type userUpdateIn struct {
		User      string    `json:"user"                 jsonschema:"its name and realm, as user_list gives it"`
		Email     *string   `json:"email,omitempty"      jsonschema:"its email address; empty takes it away"`
		FirstName *string   `json:"first_name,omitempty"`
		LastName  *string   `json:"last_name,omitempty"`
		Groups    *[]string `json:"groups,omitempty"     jsonschema:"every group it is to be in, in place of those it is in now; empty takes it out of all"`
		Expires   string    `json:"expires,omitempty"    jsonschema:"the day it stops working, as 2027-01-31, or never"`
		Enabled   *bool     `json:"enabled,omitempty"    jsonschema:"whether it may sign in"`
		Comment   *string   `json:"comment,omitempty"    jsonschema:"what it is for; empty takes it away"`
		Unlock    bool      `json:"unlock,omitempty"     jsonschema:"unlock its second factor, locked after too many wrong tries"`
		DryRun    bool      `json:"dry_run,omitempty"    jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "user_update",
		Description: "Change a user: its email and names, its groups, when it expires, whether it may sign in, or unlock its second factor. Each change is said with what it was; what is already as asked is left alone. user_password sets its password.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in userUpdateIn) (*mcp.CallToolResult, userOut, error) {
		out := userOut{Changes: []string{}, DryRun: in.DryRun}
		have, err := userNamed(ctx, r, in.User)
		if err != nil {
			return nil, out, err
		}
		now, err := entryAt(ctx, r, "/access/users/"+url.PathEscape(in.User))
		if err != nil {
			return nil, out, fmt.Errorf("reading the user %s: %w", in.User, err)
		}
		now["groups"] = strings.Join(have.Groups, ",")

		given := map[string]string{}
		for name, v := range map[string]*string{"email": in.Email, "firstname": in.FirstName, "lastname": in.LastName, "comment": in.Comment} {
			if v != nil {
				given[name] = strings.TrimSpace(*v)
			}
		}
		if in.Groups != nil {
			groups := slices.Sorted(slices.Values(*in.Groups))
			given["groups"] = strings.Join(slices.Compact(groups), ",")
		}
		if given["expire"], err = expiryOf(in.Expires); err != nil {
			return nil, out, err
		}
		if given["expire"] == "" {
			delete(given, "expire")
		}
		if in.Enabled != nil {
			given["enable"] = flagText(*in.Enabled)
		}
		if len(given) == 0 && !in.Unlock {
			return nil, out, errors.New("give something to change")
		}

		send, err := out.changesTo(now, given, nil)
		if err != nil {
			return nil, out, err
		}
		if in.Unlock && !have.Locked {
			out.noted("its second factor is not locked")
		} else if in.Unlock {
			out.did("would unlock its second factor", "unlocked its second factor")
		}
		if len(out.Changes) == 0 {
			out.noted("nothing needed doing: the user %s is already as asked", in.User)
			out.User = have

			return nil, out, nil
		}
		if in.DryRun {
			return nil, out, nil
		}

		if len(send) > 0 {
			if err := settingsCall(ctx, r.pve, http.MethodPut, "/access/users/"+url.PathEscape(in.User), send, nil); err != nil {
				return nil, out, fmt.Errorf("changing the user %s: %w", in.User, err)
			}
		}
		if in.Unlock && have.Locked {
			if _, err := r.pve.PutAccessUsersByUseridUnlockTfa(ctx, in.User); err != nil {
				return nil, out, fmt.Errorf("unlocking %s's second factor: %w", in.User, err)
			}
		}
		out.User, err = userNamed(ctx, r, in.User)

		return nil, out, err
	})

	type userPasswordIn struct {
		User         string `json:"user"              jsonschema:"its name and realm, as user_list gives it: one of the pve or pam realm"`
		PasswordFile string `json:"password_file"     jsonschema:"a file on this machine holding the new password on one line, so it stays out of the chat"`
		DryRun       bool   `json:"dry_run,omitempty" jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "user_password",
		Description: "Set a user's password from a file, for the pve realm or a node's Linux user of the pam realm; the old one stops working. PVE takes this only from root signed in with a password, which --root-password-file gives.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in userPasswordIn) (*mcp.CallToolResult, changed, error) {
		out := changed{Changes: []string{}, DryRun: in.DryRun}
		if _, err := userNamed(ctx, r, in.User); err != nil {
			return nil, out, err
		}
		password, note, err := passwordFrom(in.PasswordFile)
		if err != nil {
			return nil, out, err
		}
		out.noted("%s", note)
		out.did("would set %s's password to the one in %s", "set %s's password to the one in %s", in.User, in.PasswordFile)
		if in.DryRun {
			return nil, out, nil
		}

		root, err := r.rootHere(ctx)
		if err != nil {
			return nil, out, err
		}
		if err := settingsCall(ctx, root, http.MethodPut, "/access/password", map[string]string{"userid": in.User, "password": password}, nil); err != nil {
			return nil, out, fmt.Errorf("setting %s's password: %w", in.User, err)
		}

		return nil, out, nil
	})
}

func registerUserRemoval(r *registry) {
	type userDeleteIn struct {
		User    string `json:"user"              jsonschema:"its name and realm, as user_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type userDeleteOut struct {
		removal
		User string `json:"user"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "user_delete",
		Description: "Remove a user, with its API tokens, its place in its groups and the roles given it; it can no longer sign in. root@pam is never removed. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in userDeleteIn) (*mcp.CallToolResult, userDeleteOut, error) {
		out := userDeleteOut{User: in.User}
		if in.User == rootUser {
			return nil, out, errors.New("root@pam is never removed: every node needs it")
		}
		have, err := userNamed(ctx, r, in.User)
		if err != nil {
			return nil, out, err
		}
		grants, err := grantsOf(ctx, r, "user", in.User)
		if err != nil {
			return nil, out, err
		}

		out.goes("the user %s, who can no longer sign in", in.User)
		for _, t := range have.Tokens {
			out.goes("its API token %s, which signs in no more", t.Token)
		}
		if len(have.Groups) > 0 {
			out.goes("its place in the groups %s", strings.Join(have.Groups, ", "))
		}
		for _, g := range grants {
			out.goes("its role %s", g)
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if _, err := r.pve.DeleteAccessUsersByUserid(ctx, in.User); err != nil {
			return nil, out, fmt.Errorf("removing the user %s: %w", in.User, err)
		}
		out.done()

		return nil, out, nil
	})
}

// tokenOut is what a tool that makes or changes an API token answers.
type tokenOut struct {
	changed
	Token      *tokenRow `json:"token,omitempty"       jsonschema:"the token once made or changed; none on a dry run"`
	SecretFile string    `json:"secret_file,omitempty" jsonschema:"the file its new secret was written to, readable by its owner alone; the secret is never answered"`
}

// tokenOf is one token of a user, or nil when it has none of that name.
func tokenOf(u *userRow, name string) *tokenRow {
	if i := slices.IndexFunc(u.Tokens, func(t tokenRow) bool { return t.Token == u.User+"!"+name }); i >= 0 {
		return &u.Tokens[i]
	}

	return nil
}

// secretAnswer is what PVE answers on making a token or its secret anew: the secret, shown this once.
type secretAnswer struct {
	Value string `json:"value"`
}

// unusedPath is an error unless nothing is at path yet, so a secret never writes over a file.
func unusedPath(path string) error {
	if path == "" {
		return errors.New("give secret_file: the new file on this machine the secret is written to, as it is never answered")
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%s is there already, and a secret never writes over a file: name a new one", path)
	}

	return nil
}

func registerTokenTools(r *registry) {
	type tokenCreateIn struct {
		User       string `json:"user"               jsonschema:"the user it signs in as, as user_list gives it"`
		Token      string `json:"token"              jsonschema:"its own name: the part after the !, as ci in alice@pve!ci"`
		SecretFile string `json:"secret_file"        jsonschema:"a new file on this machine its secret is written to, readable by its owner alone: PVE shows the secret only once, and it is never answered"`
		Separate   *bool  `json:"separate,omitempty" jsonschema:"whether it may do only what acl_grant gives it, the default; false lets it do all its user may"`
		Expires    string `json:"expires,omitempty"  jsonschema:"the day it stops working, as 2027-01-31; it never does unless given"`
		Comment    string `json:"comment,omitempty"`
		DryRun     bool   `json:"dry_run,omitempty"  jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "token_create",
		Description: "Make an API token a program signs in with as a user, its secret written to a new file only its owner can read and never answered. A token of that name already there is left as it is; token_update with new_secret_file makes it a new secret.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in tokenCreateIn) (*mcp.CallToolResult, tokenOut, error) {
		out := tokenOut{Changes: []string{}, DryRun: in.DryRun}
		if !tokenName.MatchString(in.Token) {
			return nil, out, fmt.Errorf("%q is not a token name PVE takes: letters, digits, dots, dashes and underscores, starting with a letter", in.Token)
		}
		have, err := userNamed(ctx, r, in.User)
		if err != nil {
			return nil, out, err
		}
		if t := tokenOf(have, in.Token); t != nil {
			out.Token = t
			out.noted("nothing needed doing: %s is there already; token_update with new_secret_file makes it a new secret", t.Token)

			return nil, out, nil
		}
		if err := unusedPath(in.SecretFile); err != nil {
			return nil, out, err
		}

		separate := in.Separate == nil || *in.Separate
		send := map[string]string{"privsep": flagText(separate), "comment": in.Comment}
		if send["expire"], err = expiryOf(in.Expires); err != nil {
			return nil, out, err
		}
		maps.DeleteFunc(send, func(_, v string) bool { return v == "" })
		full := in.User + "!" + in.Token
		out.did("would make the API token %s, its secret written to %s", "made the API token %s, its secret written to %s", full, in.SecretFile)
		if in.DryRun {
			return nil, out, nil
		}

		f, err := newSecretFile(in.SecretFile)
		if err != nil {
			return nil, out, err
		}
		var made secretAnswer
		callErr := settingsCall(ctx, r.pve, http.MethodPost, "/access/users/"+url.PathEscape(in.User)+"/token/"+url.PathEscape(in.Token), send, &made)
		if err := secretWritten(f, made.Value); err != nil {
			return nil, out, errors.Join(callErr, err)
		}
		if callErr != nil {
			return nil, out, fmt.Errorf("making the API token %s: %w", full, callErr)
		}

		out.SecretFile = in.SecretFile
		if separate {
			out.noted("it may do nothing until acl_grant gives it roles")
		}
		if have, err = userNamed(ctx, r, in.User); err == nil {
			out.Token = tokenOf(have, in.Token)
		}

		return nil, out, err
	})

	type tokenUpdateIn struct {
		User          string  `json:"user"                      jsonschema:"the user it signs in as"`
		Token         string  `json:"token"                     jsonschema:"its own name: the part after the !"`
		Separate      *bool   `json:"separate,omitempty"        jsonschema:"whether it may do only what acl_grant gives it; false lets it do all its user may"`
		Expires       string  `json:"expires,omitempty"         jsonschema:"the day it stops working, as 2027-01-31, or never"`
		Comment       *string `json:"comment,omitempty"         jsonschema:"what it is for; empty takes it away"`
		NewSecretFile string  `json:"new_secret_file,omitempty" jsonschema:"make it a new secret, written to this new file, readable by its owner alone; the old secret stops working"`
		DryRun        bool    `json:"dry_run,omitempty"         jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "token_update",
		Description: "Change an API token: whether it may do only what it is given, when it expires, its comment, or make it a new secret, written to a new file and never answered, which stops the old one working. What is already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in tokenUpdateIn) (*mcp.CallToolResult, tokenOut, error) {
		out := tokenOut{Changes: []string{}, DryRun: in.DryRun}
		have, err := userNamed(ctx, r, in.User)
		if err != nil {
			return nil, out, err
		}
		if out.Token = tokenOf(have, in.Token); out.Token == nil {
			return nil, out, fmt.Errorf("the user %s has no API token %q: user_list lists its tokens", in.User, in.Token)
		}
		path := "/access/users/" + url.PathEscape(in.User) + "/token/" + url.PathEscape(in.Token)
		now, err := entryAt(ctx, r, path)
		if err != nil {
			return nil, out, fmt.Errorf("reading the API token %s: %w", out.Token.Token, err)
		}

		given := map[string]string{}
		if in.Separate != nil {
			given["privsep"] = flagText(*in.Separate)
		}
		if in.Comment != nil {
			given["comment"] = strings.TrimSpace(*in.Comment)
		}
		if given["expire"], err = expiryOf(in.Expires); err != nil {
			return nil, out, err
		}
		maps.DeleteFunc(given, func(k, v string) bool { return k == "expire" && v == "" })
		send, err := out.changesTo(now, given, nil)
		if err != nil {
			return nil, out, err
		}
		if in.NewSecretFile != "" {
			if err := unusedPath(in.NewSecretFile); err != nil {
				return nil, out, err
			}
			out.did("would make it a new secret, written to %s; the old one would stop working", "made it a new secret, written to %s; the old one stopped working", in.NewSecretFile)
		}
		switch {
		case len(out.Changes) == 0 && len(given) == 0:
			return nil, out, errors.New("give something to change")
		case len(out.Changes) == 0:
			out.noted("nothing needed doing: %s is already as asked", out.Token.Token)

			return nil, out, nil
		case in.DryRun:
			return nil, out, nil
		}

		if len(send) > 0 {
			if err := settingsCall(ctx, r.pve, http.MethodPut, path, send, nil); err != nil {
				return nil, out, fmt.Errorf("changing the API token %s: %w", out.Token.Token, err)
			}
		}
		if in.NewSecretFile != "" {
			f, fileErr := newSecretFile(in.NewSecretFile)
			if fileErr != nil {
				return nil, out, fileErr
			}
			var made secretAnswer
			callErr := settingsCall(ctx, r.pve, http.MethodPut, path, map[string]string{"regenerate": "1"}, &made)
			if err := secretWritten(f, made.Value); err != nil {
				return nil, out, errors.Join(callErr, err)
			}
			if callErr != nil {
				return nil, out, fmt.Errorf("making %s a new secret: %w", out.Token.Token, callErr)
			}
			out.SecretFile = in.NewSecretFile
		}
		if have, err = userNamed(ctx, r, in.User); err == nil {
			out.Token = tokenOf(have, in.Token)
		}

		return nil, out, err
	})

	type tokenDeleteIn struct {
		User    string `json:"user"              jsonschema:"the user it signs in as"`
		Token   string `json:"token"             jsonschema:"its own name: the part after the !"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type tokenDeleteOut struct {
		removal
		Token string `json:"token"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "token_delete",
		Description: "Remove an API token, with the roles given it; a program signing in with it is refused from then on. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in tokenDeleteIn) (*mcp.CallToolResult, tokenDeleteOut, error) {
		out := tokenDeleteOut{Token: in.User + "!" + in.Token}
		have, err := userNamed(ctx, r, in.User)
		if err != nil {
			return nil, out, err
		}
		if tokenOf(have, in.Token) == nil {
			return nil, out, fmt.Errorf("the user %s has no API token %q: user_list lists its tokens", in.User, in.Token)
		}
		grants, err := grantsOf(ctx, r, "token", out.Token)
		if err != nil {
			return nil, out, err
		}

		out.goes("the API token %s: whatever signs in with it is refused from then on", out.Token)
		for _, g := range grants {
			out.goes("its role %s", g)
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if _, err := r.pve.DeleteAccessUsersByUseridTokenByTokenid(ctx, in.User, in.Token); err != nil {
			return nil, out, fmt.Errorf("removing the API token %s: %w", out.Token, err)
		}
		out.done()

		return nil, out, nil
	})
}

// tfaRow is a second factor a user signs in with.
type tfaRow struct {
	User        string `json:"user"`
	ID          string `json:"id"                    jsonschema:"what tfa_delete takes to remove it"`
	Type        string `json:"type"                  jsonschema:"totp for an app's codes, webauthn or u2f for a security key, recovery for one-time keys, yubico for a YubiKey's codes"`
	Description string `json:"description,omitempty"`
	Added       string `json:"added,omitempty"       jsonschema:"when it was added"`
	Enabled     bool   `json:"enabled"`
}

// tfaRows are the users' second factors, by user and when each was added.
func tfaRows(ctx context.Context, r *registry) ([]tfaRow, error) {
	res, err := r.pve.GetAccessTfa(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the second factors: %w", err)
	}
	rows := []tfaRow{}
	for _, u := range res.Answer {
		for _, e := range u.Entries {
			rows = append(rows, tfaRow{User: u.Userid, ID: e.Id, Type: e.Type, Description: e.Description, Added: when(e.Created), Enabled: bool(e.Enable)})
		}
	}
	slices.SortStableFunc(rows, func(a, b tfaRow) int { return strings.Compare(a.User, b.User) })

	return rows, nil
}

func registerTFATools(r *registry) {
	type tfaListOut struct {
		Factors []tfaRow `json:"factors" jsonschema:"by user"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "tfa_list",
		Description: "List the second factors users sign in with besides their password: authenticator apps, security keys, one-time recovery keys and YubiKeys, each with what tfa_delete takes to remove it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpregistry.PageIn) (*mcp.CallToolResult, tfaListOut, error) {
		rows, err := tfaRows(ctx, r)
		var out tfaListOut
		out.Factors, out.PageOut = mcpregistry.Page(rows, in)

		return nil, out, err
	})

	type tfaAddIn struct {
		User        string `json:"user"                  jsonschema:"the user, as user_list gives it"`
		KeysFile    string `json:"keys_file"             jsonschema:"a new file on this machine the keys are written to, one a line, readable by its owner alone; they are never answered"`
		Description string `json:"description,omitempty"`
	}
	type tfaAddOut struct {
		changed
		ID       string `json:"id,omitempty"        jsonschema:"what tfa_delete takes to remove them"`
		KeysFile string `json:"keys_file,omitempty" jsonschema:"the file the keys were written to"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "tfa_add",
		Description: "Give a user one-time recovery keys, for when their app or security key is lost, written to a new file only its owner can read and never answered. Signing in then asks for a second factor, which one of the keys is. PVE takes this only from root signed in with a password.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in tfaAddIn) (*mcp.CallToolResult, tfaAddOut, error) {
		out := tfaAddOut{Changes: []string{}}
		if _, err := userNamed(ctx, r, in.User); err != nil {
			return nil, out, err
		}
		if err := unusedPath(in.KeysFile); err != nil {
			return nil, out, err
		}
		root, err := r.rootHere(ctx)
		if err != nil {
			return nil, out, err
		}

		f, err := newSecretFile(in.KeysFile)
		if err != nil {
			return nil, out, err
		}
		var made struct {
			ID       string   `json:"id"`
			Recovery []string `json:"recovery"`
		}
		send := map[string]string{"type": "recovery", "description": in.Description}
		maps.DeleteFunc(send, func(_, v string) bool { return v == "" })
		callErr := settingsCall(ctx, root, http.MethodPost, "/access/tfa/"+url.PathEscape(in.User), send, &made)
		if err := secretWritten(f, strings.Join(made.Recovery, "\n")); err != nil {
			return nil, out, errors.Join(callErr, err)
		}
		if callErr != nil {
			return nil, out, fmt.Errorf("giving %s recovery keys: %w", in.User, callErr)
		}

		out.ID, out.KeysFile = made.ID, in.KeysFile
		out.did("", "gave %s %d recovery keys, written to %s", in.User, len(made.Recovery), in.KeysFile)
		out.noted("signing in as %s now asks for a second factor, which one of the keys is, each once", in.User)

		return nil, out, nil
	})

	type tfaDeleteIn struct {
		User    string `json:"user"              jsonschema:"the user, as tfa_list gives it"`
		ID      string `json:"id"                jsonschema:"the second factor's id, as tfa_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type tfaDeleteOut struct {
		removal
		User string `json:"user"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "tfa_delete",
		Description: "Remove a user's second factor, as for an app or key that was lost; with none left, signing in asks for the password alone. PVE takes this only from root signed in with a password. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in tfaDeleteIn) (*mcp.CallToolResult, tfaDeleteOut, error) {
		out := tfaDeleteOut{User: in.User}
		rows, err := tfaRows(ctx, r)
		if err != nil {
			return nil, out, err
		}
		i := slices.IndexFunc(rows, func(f tfaRow) bool { return f.User == in.User && f.ID == in.ID })
		if i < 0 {
			return nil, out, fmt.Errorf("%s has no second factor %q: tfa_list lists them", in.User, in.ID)
		}

		out.goes("%s's %s second factor %s", in.User, rows[i].Type, strings.TrimSpace(rows[i].Description+" "+in.ID))
		if !slices.ContainsFunc(rows, func(f tfaRow) bool { return f.User == in.User && f.ID != in.ID }) {
			out.goes("signing in as %s asking for more than the password, as it is the last", in.User)
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		root, err := r.rootHere(ctx)
		if err != nil {
			return nil, out, err
		}
		if _, err := root.DeleteAccessTfaByUseridById(ctx, in.User, in.ID); err != nil {
			return nil, out, fmt.Errorf("removing %s's second factor: %w", in.User, err)
		}
		out.done()

		return nil, out, nil
	})
}

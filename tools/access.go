package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// What users may do and where they sign in from: groups of them, roles, which role each has where, and the realms that check their passwords.

// accessName is what PVE takes as a group's or role's name.
var accessName = regexp.MustCompile(`^[A-Za-z0-9.\-_]{1,64}$`)

// groupRow is a group of users, given roles together.
type groupRow struct {
	Group   string   `json:"group"`
	Comment string   `json:"comment,omitempty"`
	Users   []string `json:"users"             jsonschema:"its members"`
}

// groups are PVE's groups by name.
func groups(ctx context.Context, r *registry) ([]groupRow, error) {
	res, err := r.pve.GetAccessGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the groups: %w", err)
	}
	rows := make([]groupRow, 0, len(res.Answer))
	for _, g := range res.Answer {
		users := splitList(g.Users)
		slices.Sort(users)
		rows = append(rows, groupRow{Group: g.Groupid, Comment: g.Comment, Users: users})
	}
	slices.SortFunc(rows, func(a, b groupRow) int { return strings.Compare(a.Group, b.Group) })

	return rows, nil
}

// groupNamed is one group, or nil when there is none of that name.
func groupNamed(ctx context.Context, r *registry, name string) (*groupRow, error) {
	all, err := groups(ctx, r)
	if i := slices.IndexFunc(all, func(g groupRow) bool { return g.Group == name }); err == nil && i >= 0 {
		return &all[i], nil
	}

	return nil, err
}

// joinGroup puts a user in a group or takes it out, by sending every group it is to be in: PVE takes a user's groups only whole.
func (c *changed) joinGroup(ctx context.Context, r *registry, user, group string, in bool) error {
	u, err := userNamed(ctx, r, user)
	if err != nil {
		return err
	}
	now := slices.Contains(u.Groups, group)
	switch {
	case now == in:
		return nil
	case in:
		c.did("would put %s in %s", "put %s in %s", user, group)
	default:
		c.did("would take %s out of %s", "took %s out of %s", user, group)
	}
	if c.DryRun {
		return nil
	}

	groups := slices.DeleteFunc(slices.Clone(u.Groups), func(g string) bool { return g == group })
	if in {
		groups = append(groups, group)
	}
	if err := settingsCall(ctx, r.pve, http.MethodPut, "/access/users/"+url.PathEscape(user), map[string]string{"groups": strings.Join(groups, ",")}, nil); err != nil {
		return fmt.Errorf("changing %s's groups: %w", user, err)
	}

	return nil
}

// groupOut is what a tool that makes or changes a group answers.
type groupOut struct {
	changed
	Group *groupRow `json:"group,omitempty" jsonschema:"the group once made or changed; none on a dry run"`
}

func registerGroupTools(r *registry) {
	type groupListOut struct {
		Groups []groupRow `json:"groups" jsonschema:"by name"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "group_list",
		Description: "List the groups of users, which are given roles together, each with its members.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpregistry.PageIn) (*mcp.CallToolResult, groupListOut, error) {
		rows, err := groups(ctx, r)
		var out groupListOut
		out.Groups, out.PageOut = mcpregistry.Page(rows, in)

		return nil, out, err
	})

	type groupCreateIn struct {
		Group   string   `json:"group"             jsonschema:"its name: letters, digits, dots, dashes and underscores"`
		Comment string   `json:"comment,omitempty"`
		Users   []string `json:"users,omitempty"   jsonschema:"users to put in it, as user_list gives them"`
		DryRun  bool     `json:"dry_run,omitempty" jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "group_create",
		Description: "Make a group of users, which acl_grant gives roles to together, and put users in it. A group of that name already there is left as it is, and the users given are put in it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in groupCreateIn) (*mcp.CallToolResult, groupOut, error) {
		out := groupOut{Changes: []string{}, DryRun: in.DryRun}
		if !accessName.MatchString(in.Group) {
			return nil, out, fmt.Errorf("%q is not a group name PVE takes: letters, digits, dots, dashes and underscores", in.Group)
		}
		have, err := groupNamed(ctx, r, in.Group)
		if err != nil {
			return nil, out, err
		}
		if have == nil {
			out.did("would make the group %s", "made the group %s", in.Group)
			if !in.DryRun {
				send := map[string]string{"groupid": in.Group, "comment": in.Comment}
				maps.DeleteFunc(send, func(_, v string) bool { return v == "" })
				if err := settingsCall(ctx, r.pve, http.MethodPost, "/access/groups", send, nil); err != nil {
					return nil, out, fmt.Errorf("making the group %s: %w", in.Group, err)
				}
			}
		}
		for _, u := range in.Users {
			if err := out.joinGroup(ctx, r, u, in.Group, true); err != nil {
				return nil, out, err
			}
		}
		if len(out.Changes) == 0 {
			out.noted("nothing needed doing: the group %s is there already, with those users in it", in.Group)
		}
		if !in.DryRun {
			out.Group, err = groupNamed(ctx, r, in.Group)
		}

		return nil, out, err
	})

	type groupUpdateIn struct {
		Group       string   `json:"group"                  jsonschema:"its name, as group_list gives it"`
		Comment     *string  `json:"comment,omitempty"      jsonschema:"what it is for; empty takes it away"`
		AddUsers    []string `json:"add_users,omitempty"    jsonschema:"users to put in it"`
		RemoveUsers []string `json:"remove_users,omitempty" jsonschema:"users to take out of it, who stay users"`
		DryRun      bool     `json:"dry_run,omitempty"      jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "group_update",
		Description: "Change a group's comment, or put users in it and take them out; users taken out stay users. What is already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in groupUpdateIn) (*mcp.CallToolResult, groupOut, error) {
		out := groupOut{Changes: []string{}, DryRun: in.DryRun}
		have, err := groupNamed(ctx, r, in.Group)
		switch {
		case err != nil:
			return nil, out, err
		case have == nil:
			return nil, out, fmt.Errorf("there is no group %q: group_list lists them", in.Group)
		case in.Comment == nil && len(in.AddUsers)+len(in.RemoveUsers) == 0:
			return nil, out, errors.New("give a comment, or users to add or remove")
		}
		for _, u := range in.AddUsers {
			if slices.Contains(in.RemoveUsers, u) {
				return nil, out, fmt.Errorf("%s is both added and removed: do one", u)
			}
		}

		if in.Comment != nil {
			send, diffErr := out.changesTo(map[string]string{"comment": have.Comment}, map[string]string{"comment": strings.TrimSpace(*in.Comment)}, nil)
			if diffErr != nil {
				return nil, out, diffErr
			}
			if len(send) > 0 && !in.DryRun {
				if err := settingsCall(ctx, r.pve, http.MethodPut, "/access/groups/"+url.PathEscape(in.Group), send, nil); err != nil {
					return nil, out, fmt.Errorf("changing the group %s: %w", in.Group, err)
				}
			}
		}
		for _, u := range in.AddUsers {
			if err := out.joinGroup(ctx, r, u, in.Group, true); err != nil {
				return nil, out, err
			}
		}
		for _, u := range in.RemoveUsers {
			if err := out.joinGroup(ctx, r, u, in.Group, false); err != nil {
				return nil, out, err
			}
		}
		if len(out.Changes) == 0 {
			out.noted("nothing needed doing: the group %s is already as asked", in.Group)
		}
		out.Group, err = groupNamed(ctx, r, in.Group)

		return nil, out, err
	})

	type groupDeleteIn struct {
		Group   string `json:"group"             jsonschema:"its name, as group_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type groupDeleteOut struct {
		removal
		Group string `json:"group"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "group_delete",
		Description: "Remove a group and the roles given it; its members stay users, without what the group gave them. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in groupDeleteIn) (*mcp.CallToolResult, groupDeleteOut, error) {
		out := groupDeleteOut{Group: in.Group}
		have, err := groupNamed(ctx, r, in.Group)
		switch {
		case err != nil:
			return nil, out, err
		case have == nil:
			return nil, out, fmt.Errorf("there is no group %q: group_list lists them", in.Group)
		}
		grants, err := grantsOf(ctx, r, "group", in.Group)
		if err != nil {
			return nil, out, err
		}

		out.goes("the group %s", in.Group)
		if len(have.Users) > 0 {
			out.goes("what it gave its members %s, who stay users", strings.Join(have.Users, ", "))
		}
		for _, g := range grants {
			out.goes("its role %s", g)
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if _, err := r.pve.DeleteAccessGroupsByGroupid(ctx, in.Group); err != nil {
			return nil, out, fmt.Errorf("removing the group %s: %w", in.Group, err)
		}
		out.done()

		return nil, out, nil
	})
}

// roleRow is a role: privileges given together.
type roleRow struct {
	Role       string   `json:"role"`
	Privileges []string `json:"privileges" jsonschema:"what it lets its holder do, by PVE's names: VM.PowerMgmt, Datastore.Audit"`
	BuiltIn    bool     `json:"built_in"   jsonschema:"one PVE comes with, which is never changed or removed"`
}

// roles are PVE's roles by name.
func roles(ctx context.Context, r *registry) ([]roleRow, error) {
	res, err := r.pve.GetAccessRoles(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the roles: %w", err)
	}
	rows := make([]roleRow, 0, len(res.Answer))
	for _, role := range res.Answer {
		privs := splitList(role.Privs)
		slices.Sort(privs)
		rows = append(rows, roleRow{Role: role.Roleid, Privileges: privs, BuiltIn: bool(role.Special)})
	}
	slices.SortFunc(rows, func(a, b roleRow) int { return strings.Compare(a.Role, b.Role) })

	return rows, nil
}

// roleNamed is one role, or an error naming where the roles are listed when there is none of that name.
func roleNamed(ctx context.Context, r *registry, name string) (*roleRow, error) {
	all, err := roles(ctx, r)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(all, func(role roleRow) bool { return role.Role == name }); i >= 0 {
		return &all[i], nil
	}

	return nil, missing{fmt.Errorf("there is no role %q: role_list lists them", name)}
}

// roleOut is what a tool that makes or changes a role answers.
type roleOut struct {
	changed
	Role *roleRow `json:"role,omitempty" jsonschema:"the role once made or changed; none on a dry run"`
}

func registerRoleTools(r *registry) {
	type roleListOut struct {
		Roles []roleRow `json:"roles" jsonschema:"by name"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "role_list",
		Description: "List the roles acl_grant gives, each with the privileges it holds: those PVE comes with, such as Administrator and PVEVMUser, and those made here.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpregistry.PageIn) (*mcp.CallToolResult, roleListOut, error) {
		rows, err := roles(ctx, r)
		var out roleListOut
		out.Roles, out.PageOut = mcpregistry.Page(rows, in)

		return nil, out, err
	})

	type roleCreateIn struct {
		Role       string   `json:"role"              jsonschema:"its name: letters, digits, dots, dashes and underscores"`
		Privileges []string `json:"privileges"        jsonschema:"what it lets its holder do, by PVE's names: [\"VM.Audit\", \"VM.PowerMgmt\"]"`
		DryRun     bool     `json:"dry_run,omitempty" jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "role_create",
		Description: "Make a role from privileges by PVE's names, for acl_grant to give. A role of that name already there is left as it is; role_update changes it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in roleCreateIn) (*mcp.CallToolResult, roleOut, error) {
		out := roleOut{Changes: []string{}, DryRun: in.DryRun}
		if !accessName.MatchString(in.Role) {
			return nil, out, fmt.Errorf("%q is not a role name PVE takes: letters, digits, dots, dashes and underscores", in.Role)
		}
		switch have, err := roleNamed(ctx, r, in.Role); {
		case err == nil:
			out.Role = have
			out.noted("nothing needed doing: there is a role %s already; role_update changes it", in.Role)

			return nil, out, nil
		case !isMissing(err):
			return nil, out, err
		}

		privs := slices.Compact(slices.Sorted(slices.Values(in.Privileges)))
		out.did("would make the role %s, of %s", "made the role %s, of %s", in.Role, strings.Join(privs, ", "))
		if in.DryRun {
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/access/roles", map[string]string{"roleid": in.Role, "privs": strings.Join(privs, ",")}, nil); err != nil {
			return nil, out, fmt.Errorf("making the role %s: %w", in.Role, err)
		}
		var err error
		out.Role, err = roleNamed(ctx, r, in.Role)

		return nil, out, err
	})

	type roleUpdateIn struct {
		Role       string    `json:"role"                 jsonschema:"its name, as role_list gives it"`
		Privileges *[]string `json:"privileges,omitempty" jsonschema:"every privilege it is to hold, in place of those it holds now"`
		Add        []string  `json:"add,omitempty"        jsonschema:"privileges to give it besides those it holds"`
		Remove     []string  `json:"remove,omitempty"     jsonschema:"privileges to take from it"`
		DryRun     bool      `json:"dry_run,omitempty"    jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "role_update",
		Description: "Change the privileges a role made here holds: all of them at once, or some added and taken away. Whoever holds the role gains or loses them at once. A role PVE comes with is never changed.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in roleUpdateIn) (*mcp.CallToolResult, roleOut, error) {
		out := roleOut{Changes: []string{}, DryRun: in.DryRun}
		have, err := roleNamed(ctx, r, in.Role)
		switch {
		case err != nil:
			return nil, out, err
		case have.BuiltIn:
			return nil, out, fmt.Errorf("%s is a role PVE comes with, which is never changed: role_create makes one to change", in.Role)
		case in.Privileges == nil && len(in.Add)+len(in.Remove) == 0:
			return nil, out, errors.New("give privileges, or some to add or remove")
		}

		want := slices.Clone(have.Privileges)
		if in.Privileges != nil {
			want = slices.Clone(*in.Privileges)
		}
		want = append(want, in.Add...)
		want = slices.DeleteFunc(want, func(p string) bool { return slices.Contains(in.Remove, p) })
		want = slices.Compact(slices.Sorted(slices.Values(want)))
		for _, p := range want {
			if !slices.Contains(have.Privileges, p) {
				out.did("would give it %s", "gave it %s", p)
			}
		}
		for _, p := range have.Privileges {
			if !slices.Contains(want, p) {
				out.did("would take %s from it", "took %s from it", p)
			}
		}
		switch {
		case len(out.Changes) == 0:
			out.Role = have
			out.noted("nothing needed doing: the role %s already holds just those", in.Role)

			return nil, out, nil
		case len(want) == 0:
			return nil, out, fmt.Errorf("that leaves %s holding nothing: role_delete removes it", in.Role)
		case in.DryRun:
			return nil, out, nil
		}

		if err := settingsCall(ctx, r.pve, http.MethodPut, "/access/roles/"+url.PathEscape(in.Role), map[string]string{"privs": strings.Join(want, ",")}, nil); err != nil {
			return nil, out, fmt.Errorf("changing the role %s: %w", in.Role, err)
		}
		out.Role, err = roleNamed(ctx, r, in.Role)

		return nil, out, err
	})

	type roleDeleteIn struct {
		Role    string `json:"role"              jsonschema:"its name, as role_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type roleDeleteOut struct {
		removal
		Role string `json:"role"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "role_delete",
		Description: "Remove a role made here, and with it every place it was given; a role PVE comes with is never removed. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in roleDeleteIn) (*mcp.CallToolResult, roleDeleteOut, error) {
		out := roleDeleteOut{Role: in.Role}
		have, err := roleNamed(ctx, r, in.Role)
		switch {
		case err != nil:
			return nil, out, err
		case have.BuiltIn:
			return nil, out, fmt.Errorf("%s is a role PVE comes with, which is never removed", in.Role)
		}
		acl, err := aclRows(ctx, r)
		if err != nil {
			return nil, out, err
		}

		out.goes("the role %s, of %s", in.Role, strings.Join(have.Privileges, ", "))
		for _, a := range acl {
			if a.Role == in.Role {
				out.goes("what it gave %s on %s", a.Who, a.Path)
			}
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if _, err := r.pve.DeleteAccessRolesByRoleid(ctx, in.Role); err != nil {
			return nil, out, fmt.Errorf("removing the role %s: %w", in.Role, err)
		}
		out.done()

		return nil, out, nil
	})
}

// aclRow is one role given to a user, group or API token on part of the cluster.
type aclRow struct {
	Path      string `json:"path"      jsonschema:"what it covers: / for all, /vms/100, /storage/local, /pool/lab, /nodes/pve1, /sdn/zones/lab"`
	Role      string `json:"role"`
	Who       string `json:"who"       jsonschema:"the user, group or API token given it"`
	Kind      string `json:"kind"      jsonschema:"user, group or token"`
	Propagate bool   `json:"propagate" jsonschema:"whether it covers what is below the path too"`
}

// aclRows are who has which role where, by path, then who.
func aclRows(ctx context.Context, r *registry) ([]aclRow, error) {
	res, err := r.pve.GetAccessAcl(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading who may do what: %w", err)
	}
	rows := make([]aclRow, 0, len(res.Answer))
	for _, a := range res.Answer {
		rows = append(rows, aclRow{Path: a.Path, Role: a.Roleid, Who: a.Ugid, Kind: a.Type, Propagate: bool(a.Propagate)})
	}
	slices.SortFunc(rows, func(a, b aclRow) int {
		return strings.Compare(a.Path+"\x00"+a.Who+"\x00"+a.Role, b.Path+"\x00"+b.Who+"\x00"+b.Role)
	})

	return rows, nil
}

// aclIn is roles on a path and who they are for.
type aclIn struct {
	Path   string   `json:"path"             jsonschema:"what it covers: / for all, /vms/100, /storage/local, /pool/lab, /nodes/pve1, /sdn/zones/lab"`
	Roles  []string `json:"roles"            jsonschema:"roles, as role_list gives them"`
	Users  []string `json:"users,omitempty"  jsonschema:"users, as user_list gives them"`
	Groups []string `json:"groups,omitempty" jsonschema:"groups, as group_list gives them"`
	Tokens []string `json:"tokens,omitempty" jsonschema:"API tokens by full id, alice@pve!ci"`
}

// pairs are each role for each one named, as aclRows says them, and an error when either is missing.
func (in aclIn) pairs() ([]aclRow, error) {
	if !strings.HasPrefix(in.Path, "/") {
		return nil, fmt.Errorf("path %q does not start with /: / covers all", in.Path)
	}
	if len(in.Roles) == 0 || len(in.Users)+len(in.Groups)+len(in.Tokens) == 0 {
		return nil, errors.New("give roles, and users, groups or tokens")
	}
	out := []aclRow{}
	for kind, names := range map[string][]string{"user": in.Users, "group": in.Groups, "token": in.Tokens} {
		for _, who := range names {
			for _, role := range in.Roles {
				out = append(out, aclRow{Path: in.Path, Role: role, Who: who, Kind: kind})
			}
		}
	}
	slices.SortFunc(out, func(a, b aclRow) int { return strings.Compare(a.Who+"\x00"+a.Role, b.Who+"\x00"+b.Role) })

	return out, nil
}

// send is the change to the list PVE takes for these roles and whom they are for.
func (in aclIn) send() map[string]string {
	send := map[string]string{"path": in.Path, "roles": strings.Join(in.Roles, ","), "users": strings.Join(in.Users, ","), "groups": strings.Join(in.Groups, ","), "tokens": strings.Join(in.Tokens, ",")}
	maps.DeleteFunc(send, func(_, v string) bool { return v == "" })

	return send
}

func registerACLTools(r *registry) {
	type aclListIn struct {
		Path string `json:"path,omitempty" jsonschema:"only what is given on this path"`
		Who  string `json:"who,omitempty"  jsonschema:"only what is given this user, group or API token"`
		mcpregistry.PageIn
	}
	type aclListOut struct {
		Entries []aclRow `json:"entries" jsonschema:"by path, then who"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "acl_list",
		Description: "List who may do what where: each role given to a user, group or API token on a path, and whether it covers what is below. root@pam may do everything and is not listed.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in aclListIn) (*mcp.CallToolResult, aclListOut, error) {
		rows, err := aclRows(ctx, r)
		rows = slices.DeleteFunc(rows, func(a aclRow) bool { return in.Path != "" && a.Path != in.Path || in.Who != "" && a.Who != in.Who })
		var out aclListOut
		out.Entries, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, err
	})

	type aclGrantIn struct {
		aclIn
		Propagate *bool `json:"propagate,omitempty" jsonschema:"whether it covers what is below the path too, the default"`
		DryRun    bool  `json:"dry_run,omitempty"   jsonschema:"say what would be given and give nothing"`
	}
	type aclOut struct {
		changed
		Entries []aclRow `json:"entries,omitempty" jsonschema:"what is given on the path once changed"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "acl_grant",
		Description: "Give users, groups or API tokens roles on part of the cluster: all of it at /, or a guest, storage, pool, node or network zone, and by default what is below it. What is given already is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in aclGrantIn) (*mcp.CallToolResult, aclOut, error) {
		out := aclOut{Changes: []string{}, DryRun: in.DryRun}
		want, err := in.pairs()
		if err != nil {
			return nil, out, err
		}
		have, err := aclRows(ctx, r)
		if err != nil {
			return nil, out, err
		}

		propagate := in.Propagate == nil || *in.Propagate
		below := map[bool]string{true: " and what is below", false: " alone"}[propagate]
		for _, w := range want {
			if !slices.ContainsFunc(have, func(a aclRow) bool {
				return a.Path == w.Path && a.Role == w.Role && a.Who == w.Who && a.Propagate == propagate
			}) {
				out.did("would give %s %s on %s%s", "gave %s %s on %s%s", w.Who, w.Role, w.Path, below)
			}
		}
		if len(out.Changes) == 0 {
			out.noted("nothing needed doing: that is given already")

			return nil, out, nil
		}
		if in.DryRun {
			return nil, out, nil
		}

		send := in.send()
		send["propagate"] = flagText(propagate)
		if err := settingsCall(ctx, r.pve, http.MethodPut, "/access/acl", send, nil); err != nil {
			return nil, out, fmt.Errorf("giving roles on %s: %w", in.Path, err)
		}
		all, err := aclRows(ctx, r)
		out.Entries = slices.DeleteFunc(all, func(a aclRow) bool { return a.Path != in.Path })

		return nil, out, err
	})

	type aclRevokeIn struct {
		aclIn
		Confirm bool `json:"confirm,omitempty" jsonschema:"take them away: without this the answer says what would go and takes nothing"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "acl_revoke",
		Description: "Take roles on a path away from users, groups or API tokens; what they hold elsewhere stays. Without confirm the answer says what would go and takes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in aclRevokeIn) (*mcp.CallToolResult, removal, error) {
		var out removal
		want, err := in.pairs()
		if err != nil {
			return nil, out, err
		}
		have, err := aclRows(ctx, r)
		if err != nil {
			return nil, out, err
		}

		for _, w := range want {
			if slices.ContainsFunc(have, func(a aclRow) bool { return a.Path == w.Path && a.Role == w.Role && a.Who == w.Who }) {
				out.goes("%s's %s on %s", w.Who, w.Role, w.Path)
			}
		}
		switch {
		case len(out.WouldGo) == 0:
			out.Note = "nothing needed doing: none of that is given on " + in.Path

			return nil, out, nil
		case !in.Confirm:
			out.Note = "nothing was taken away: confirm takes it"

			return nil, out, nil
		}

		send := in.send()
		send["delete"] = "1"
		if err := settingsCall(ctx, r.pve, http.MethodPut, "/access/acl", send, nil); err != nil {
			return nil, out, fmt.Errorf("taking roles on %s away: %w", in.Path, err)
		}
		out.done()

		return nil, out, nil
	})
}

// realmRow is somewhere users sign in from: the nodes' Linux users, PVE's own, a directory or an OpenID provider.
type realmRow struct {
	Realm    string            `json:"realm"`
	Type     string            `json:"type"               jsonschema:"pam for the nodes' Linux users, pve for those PVE keeps itself, ldap, ad for Active Directory, or openid"`
	Default  bool              `json:"default,omitempty"  jsonschema:"the realm the sign-in page offers first"`
	Comment  string            `json:"comment,omitempty"`
	Settings map[string]string `json:"settings,omitempty" jsonschema:"its other settings by PVE's names, as realm_update takes them"`
}

// madeRealms are the kinds of realm made here: pam and pve come with PVE, one of each.
var madeRealms = []string{"ldap", "ad", "openid"}

// realms are the realms users sign in from, by name, each with its settings.
func realms(ctx context.Context, r *registry) ([]realmRow, error) {
	res, err := r.pve.GetAccessDomains(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the realms: %w", err)
	}
	rows := make([]realmRow, 0, len(res.Answer))
	for _, d := range res.Answer {
		settings, err := entryAt(ctx, r, "/access/domains/"+url.PathEscape(d.Realm))
		if err != nil {
			return nil, fmt.Errorf("reading the realm %s: %w", d.Realm, err)
		}
		row := realmRow{Realm: d.Realm, Type: d.Type, Default: settings["default"] == "1", Comment: d.Comment, Settings: settings}
		for _, k := range []string{"digest", "type", "comment", "default"} {
			delete(row.Settings, k)
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b realmRow) int { return strings.Compare(a.Realm, b.Realm) })

	return rows, nil
}

// realmNamed is one realm, or an error naming where the realms are listed when there is none of that name.
func realmNamed(ctx context.Context, r *registry, name string) (*realmRow, error) {
	all, err := realms(ctx, r)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(all, func(d realmRow) bool { return d.Realm == name }); i >= 0 {
		return &all[i], nil
	}

	return nil, missing{fmt.Errorf("there is no realm %q: realm_list lists them", name)}
}

// realmSecrets are a realm's secrets from the files given, by PVE's names, with a change said for each and a note for a file others can read.
func (c *changed) realmSecrets(passwordFile, clientKeyFile string) (map[string]string, error) {
	out := map[string]string{}
	for name, file := range map[string]string{"password": passwordFile, "client-key": clientKeyFile} {
		if file == "" {
			continue
		}
		secret, note, err := passwordFrom(file)
		if err != nil {
			return nil, err
		}
		out[name] = secret
		c.noted("%s", note)
		c.did("would set its %s to the one in %s", "set its %s to the one in %s", name, file)
	}

	return out, nil
}

// realmOut is what a tool that makes or changes a realm answers.
type realmOut struct {
	changed
	Realm *realmRow `json:"realm,omitempty" jsonschema:"the realm once made or changed; none on a dry run"`
}

func registerRealmTools(r *registry) {
	type realmListOut struct {
		Realms []realmRow `json:"realms" jsonschema:"by name"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "realm_list",
		Description: "List the realms users sign in from: the nodes' Linux users (pam), PVE's own (pve), and any LDAP or Active Directory server or OpenID provider, each with its settings. Passwords and keys are never shown.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpregistry.PageIn) (*mcp.CallToolResult, realmListOut, error) {
		rows, err := realms(ctx, r)
		var out realmListOut
		out.Realms, out.PageOut = mcpregistry.Page(rows, in)

		return nil, out, err
	})

	type realmCreateIn struct {
		Realm         string            `json:"realm"                     jsonschema:"its name, which users sign in as name@realm"`
		Type          string            `json:"type"                      jsonschema:"ldap, ad for Active Directory, or openid"`
		Settings      map[string]string `json:"settings"                  jsonschema:"its settings by PVE's names: for ldap server1, base_dn and user_attr; for ad server1 and domain; for openid issuer-url and client-id"`
		PasswordFile  string            `json:"password_file,omitempty"   jsonschema:"for ldap or ad, a file on this machine holding the password of the bind_dn it signs in as, kept out of the chat"`
		ClientKeyFile string            `json:"client_key_file,omitempty" jsonschema:"for openid, a file on this machine holding the client's key, kept out of the chat"`
		Comment       string            `json:"comment,omitempty"`
		DryRun        bool              `json:"dry_run,omitempty"         jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "realm_create",
		Description: "Add a realm users sign in from: an LDAP or Active Directory server, or an OpenID provider. Its password or key is read from a file and never answered. A realm of that name already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in realmCreateIn) (*mcp.CallToolResult, realmOut, error) {
		out := realmOut{Changes: []string{}, DryRun: in.DryRun}
		if !slices.Contains(madeRealms, in.Type) {
			return nil, out, fmt.Errorf("type %q is not one made here: %s", in.Type, strings.Join(madeRealms, ", "))
		}
		switch have, err := realmNamed(ctx, r, in.Realm); {
		case err == nil:
			out.Realm = have
			out.noted("nothing needed doing: there is a realm %s already; realm_update changes it", in.Realm)

			return nil, out, nil
		case !isMissing(err):
			return nil, out, err
		}
		send, err := merged(in.Settings, map[string]string{"realm": in.Realm, "type": in.Type, "comment": in.Comment})
		if err != nil {
			return nil, out, err
		}
		maps.DeleteFunc(send, func(_, v string) bool { return v == "" })

		out.did("would add the %s realm %s", "added the %s realm %s", in.Type, in.Realm)
		secrets, err := out.realmSecrets(in.PasswordFile, in.ClientKeyFile)
		if err != nil || in.DryRun {
			return nil, out, err
		}
		maps.Copy(send, secrets)
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/access/domains", send, nil); err != nil {
			return nil, out, fmt.Errorf("adding the realm %s: %w", in.Realm, err)
		}
		out.Realm, err = realmNamed(ctx, r, in.Realm)

		return nil, out, err
	})

	type realmUpdateIn struct {
		Realm         string            `json:"realm"                     jsonschema:"its name, as realm_list gives it"`
		Settings      map[string]string `json:"settings,omitempty"        jsonschema:"settings to set, by PVE's names, as realm_list gives them: {\"comment\": \"staff\", \"default\": \"1\"}"`
		Remove        []string          `json:"remove,omitempty"          jsonschema:"settings to take away, by name"`
		PasswordFile  string            `json:"password_file,omitempty"   jsonschema:"for ldap or ad, a file holding a new bind password"`
		ClientKeyFile string            `json:"client_key_file,omitempty" jsonschema:"for openid, a file holding a new client key"`
		DryRun        bool              `json:"dry_run,omitempty"         jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "realm_update",
		Description: "Change a realm's settings by PVE's names, make it the one the sign-in page offers first, or give it a new password or key from a file. Each change is said with what it was; what is already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in realmUpdateIn) (*mcp.CallToolResult, realmOut, error) {
		out := realmOut{Changes: []string{}, DryRun: in.DryRun}
		if _, err := realmNamed(ctx, r, in.Realm); err != nil {
			return nil, out, err
		}
		path := "/access/domains/" + url.PathEscape(in.Realm)
		now, err := entryAt(ctx, r, path)
		if err != nil {
			return nil, out, fmt.Errorf("reading the realm %s: %w", in.Realm, err)
		}
		given, err := merged(in.Settings, nil)
		if err != nil {
			return nil, out, err
		}
		if len(given)+len(in.Remove) == 0 && in.PasswordFile == "" && in.ClientKeyFile == "" {
			return nil, out, errors.New("give settings to set, remove to take away, or a password or key file")
		}

		send, err := out.changesTo(now, given, in.Remove)
		if err != nil {
			return nil, out, err
		}
		secrets, err := out.realmSecrets(in.PasswordFile, in.ClientKeyFile)
		switch {
		case err != nil:
			return nil, out, err
		case len(out.Changes) == 0:
			out.noted("nothing needed doing: the realm %s is already as asked", in.Realm)

			return nil, out, nil
		case in.DryRun:
			return nil, out, nil
		}

		maps.Copy(send, secrets)
		withDigest(send, now)
		if err := settingsCall(ctx, r.pve, http.MethodPut, path, send, nil); err != nil {
			return nil, out, fmt.Errorf("changing the realm %s: %w", in.Realm, err)
		}
		out.Realm, err = realmNamed(ctx, r, in.Realm)

		return nil, out, err
	})

	type realmDeleteIn struct {
		Realm   string `json:"realm"             jsonschema:"its name, as realm_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type realmDeleteOut struct {
		removal
		Realm string `json:"realm"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "realm_delete",
		Description: "Remove a realm made here, an LDAP or Active Directory server or an OpenID provider; its users can no longer sign in. pam and pve come with PVE and are never removed. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in realmDeleteIn) (*mcp.CallToolResult, realmDeleteOut, error) {
		out := realmDeleteOut{Realm: in.Realm}
		have, err := realmNamed(ctx, r, in.Realm)
		switch {
		case err != nil:
			return nil, out, err
		case !slices.Contains(madeRealms, have.Type):
			return nil, out, fmt.Errorf("%s is the %s realm PVE comes with, which is never removed", in.Realm, have.Type)
		}
		all, err := users(ctx, r)
		if err != nil {
			return nil, out, err
		}

		out.goes("the %s realm %s", have.Type, in.Realm)
		of := []string{}
		for _, u := range all {
			if strings.HasSuffix(u.User, "@"+in.Realm) {
				of = append(of, u.User)
			}
		}
		if len(of) > 0 {
			out.goes("signing in for its users %s", strings.Join(of, ", "))
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if _, err := r.pve.DeleteAccessDomainsByRealm(ctx, in.Realm); err != nil {
			return nil, out, fmt.Errorf("removing the realm %s: %w", in.Realm, err)
		}
		out.done()

		return nil, out, nil
	})

	type realmSyncIn struct {
		Realm          string   `json:"realm"                     jsonschema:"an LDAP or Active Directory realm, as realm_list gives it"`
		Scope          string   `json:"scope,omitempty"           jsonschema:"what to bring in: users, groups, or both, the default"`
		RemoveVanished []string `json:"remove_vanished,omitempty" jsonschema:"for users and groups gone from the server, what goes here too: entry for the user or group itself, acl for the roles given it, properties for what it no longer has there"`
		EnableNew      *bool    `json:"enable_new,omitempty"      jsonschema:"whether users brought in may sign in at once, the default"`
		DryRun         bool     `json:"dry_run,omitempty"         jsonschema:"have PVE work out what would change, said in the task's log, and change nothing"`
		Wait           int      `json:"wait,omitempty"            jsonschema:"seconds to wait for it to end, 600 at most: 0 waits two minutes, less than 0 not at all"`
	}
	type realmSyncOut struct {
		changed
		Task *taskRow `json:"task,omitempty" jsonschema:"the task it ran, which task_log says the details of"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "realm_sync",
		Description: "Bring an LDAP or Active Directory realm's users and groups in from its server, and say what goes for those gone from it. A dry run has PVE work out what would change, which task_log shows, and changes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in realmSyncIn) (*mcp.CallToolResult, realmSyncOut, error) {
		out := realmSyncOut{Changes: []string{}, DryRun: in.DryRun}
		have, err := realmNamed(ctx, r, in.Realm)
		switch {
		case err != nil:
			return nil, out, err
		case have.Type != "ldap" && have.Type != "ad":
			return nil, out, fmt.Errorf("%s is a %s realm, and only an LDAP or Active Directory one is brought in from its server", in.Realm, have.Type)
		}
		scope := cmp.Or(in.Scope, "both")
		if !slices.Contains([]string{"users", "groups", "both"}, scope) {
			return nil, out, fmt.Errorf("scope %q is not users, groups or both", in.Scope)
		}
		for _, v := range in.RemoveVanished {
			if !slices.Contains([]string{"entry", "acl", "properties"}, v) {
				return nil, out, fmt.Errorf("remove_vanished %q is not entry, acl or properties", v)
			}
		}

		send := map[string]string{"scope": scope, "dry-run": flagText(in.DryRun), "remove-vanished": cmp.Or(strings.Join(in.RemoveVanished, ";"), "none")}
		if in.EnableNew != nil {
			send["enable-new"] = flagText(*in.EnableNew)
		}
		out.did("had PVE work out what bringing in %s's %s would change", "brought in %s's %s", in.Realm, scope)
		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/access/domains/"+url.PathEscape(in.Realm)+"/sync", send, &upid); err != nil {
			return nil, out, fmt.Errorf("bringing in the realm %s: %w", in.Realm, err)
		}
		out.Task, err = followTask(ctx, r, &upid, "bringing in "+in.Realm, in.Wait, 2*time.Minute)
		out.stillRunning(out.Task)
		if in.DryRun {
			out.noted("task_log says what would change")
		}

		return nil, out, err
	})
}

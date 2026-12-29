package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// High availability: the guests it looks after, restarting or moving one whose node fails, the rules that say where they may run, and whether it
// acts at all.

// haStates are what high availability can be told to keep a guest: running, stopped, stopped and left so, or left alone.
var haStates = []string{"started", "stopped", "disabled", "ignored"}

// ruleName is a name PVE takes for a rule.
var ruleName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// haSID is a guest as high availability names it: vm:100 for a virtual machine, ct:101 for a container.
func haSID(g guestRef) string {
	if g.Type == typeContainer {
		return "ct:" + strconv.FormatInt(g.VMID, 10)
	}

	return "vm:" + strconv.FormatInt(g.VMID, 10)
}

// sidID is the guest id in a high availability name, vm:100 or ct:101, and 0 for a name that holds none.
func sidID(sid string) int64 {
	_, id, _ := strings.Cut(sid, ":")
	n, _ := strconv.ParseInt(id, 10, 64)

	return n
}

// haResourceRow is a guest high availability looks after.
type haResourceRow struct {
	VMID        int64    `json:"vmid"              jsonschema:"the guest's id"`
	Name        string   `json:"name"              jsonschema:"the guest's name"`
	SID         string   `json:"sid"               jsonschema:"the guest as high availability names it: vm:100 or ct:101"`
	Wanted      string   `json:"wanted"            jsonschema:"what high availability is to keep it: started, stopped, disabled, or ignored, where it is left alone"`
	State       string   `json:"state,omitempty"   jsonschema:"what high availability says of it now: started, stopped, starting, migrate, fence, error and the like"`
	Node        string   `json:"node,omitempty"    jsonschema:"the node it is on"`
	MaxRestart  int64    `json:"max_restart"       jsonschema:"how often it is restarted on its node after failing to start, before it is moved"`
	MaxRelocate int64    `json:"max_relocate"      jsonschema:"how often it is moved to another node after failing to start there, before it is given up on"`
	Failback    bool     `json:"failback"          jsonschema:"whether it goes back to the node a rule prefers once that node is up again"`
	Comment     string   `json:"comment,omitempty" jsonschema:"what it is for, as written"`
	Rules       []string `json:"rules"             jsonschema:"the rules that name it, which ha_rule_list describes"`
}

// haRuleRow is a rule of where high availability may run guests.
type haRuleRow struct {
	Rule     string   `json:"rule"               jsonschema:"its name"`
	Type     string   `json:"type"               jsonschema:"node-affinity, which keeps guests to some nodes, or resource-affinity, which keeps guests together or apart"`
	Guests   []int64  `json:"guests"             jsonschema:"the guests it names, by id"`
	Nodes    []string `json:"nodes,omitempty"    jsonschema:"for node-affinity, the nodes it keeps them to, each with its priority where one is given, pve1:2; the highest that is up is used"`
	Affinity string   `json:"affinity,omitempty" jsonschema:"for resource-affinity, positive to keep them on one node, negative to keep them on different ones"`
	Strict   bool     `json:"strict"             jsonschema:"for node-affinity, whether they may run only on its nodes; otherwise they go elsewhere when none of them is up"`
	Enabled  bool     `json:"enabled"            jsonschema:"whether it is followed"`
	Comment  string   `json:"comment,omitempty"  jsonschema:"what it is for, as written"`
}

// haResourceSettings are the guests high availability looks after, each as its settings by PVE's names, by its high availability name. The list is
// read whole, as the client's record of it leaves out most of what PVE sends.
func haResourceSettings(ctx context.Context, r *registry) (map[string]map[string]string, error) {
	var raw []map[string]json.RawMessage
	if _, err := r.pve.GetClusterHaResources(client.AnswerInto(ctx, &raw)); err != nil {
		return nil, fmt.Errorf("listing the guests high availability looks after: %w", err)
	}

	return byName(raw, "sid"), nil
}

// haRules are high availability's rules, each as its settings by PVE's names, by name.
func haRules(ctx context.Context, r *registry) (map[string]map[string]string, error) {
	var raw []map[string]json.RawMessage
	if _, err := r.pve.GetClusterHaRules(client.AnswerInto(ctx, &raw)); err != nil {
		return nil, fmt.Errorf("listing high availability's rules: %w", err)
	}

	return byName(raw, "rule"), nil
}

// byName is a list read whole, each entry as its settings by PVE's names, by the setting that names it.
func byName(raw []map[string]json.RawMessage, key string) map[string]map[string]string {
	out := make(map[string]map[string]string, len(raw))
	for _, entry := range raw {
		s := settingsOf(entry)
		out[s[key]] = s
	}

	return out
}

// ruleRowOf is a rule as its settings say it.
func ruleRowOf(s map[string]string) haRuleRow {
	row := haRuleRow{Rule: s["rule"], Type: s["type"], Guests: []int64{}, Affinity: s["affinity"], Strict: s["strict"] == "1", Enabled: s["disable"] != "1", Comment: s["comment"]}
	for _, sid := range splitList(s["resources"]) {
		row.Guests = append(row.Guests, sidID(sid))
	}
	slices.Sort(row.Guests)
	row.Nodes = splitList(s["nodes"])

	return row
}

// splitList is a list PVE writes between commas, without its spaces and empty items.
func splitList(s string) []string {
	out := []string{}
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}

	return out
}

// haResourceRows are the guests high availability looks after, with how each is now and the rules that name it, by id.
func haResourceRows(ctx context.Context, r *registry) ([]haResourceRow, error) {
	settings, err := haResourceSettings(ctx, r)
	if err != nil {
		return nil, err
	}
	rules, err := haRules(ctx, r)
	if err != nil {
		return nil, err
	}
	status, err := r.pve.GetClusterHaStatusCurrent(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading high availability's state: %w", err)
	}
	guests, err := guestRows(ctx, r)
	if err != nil {
		return nil, err
	}

	rows := make([]haResourceRow, 0, len(settings))
	for sid, s := range settings {
		row := haResourceRow{VMID: sidID(sid), SID: sid, Wanted: cmp.Or(s["state"], "started"), MaxRestart: settingNumber(s, "max_restart", 1), MaxRelocate: settingNumber(s, "max_relocate", 1), Failback: s["failback"] != "0", Comment: s["comment"], Rules: []string{}}
		if i := slices.IndexFunc(guests, func(g guestRow) bool { return g.VMID == row.VMID }); i >= 0 {
			row.Name, row.Node = guests[i].Name, guests[i].Node
		}
		for _, e := range status.Answer {
			if e.Sid == sid {
				row.State, row.Node = e.State, cmp.Or(e.Node, row.Node)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(rules)) {
			if slices.Contains(splitList(rules[name]["resources"]), sid) {
				row.Rules = append(row.Rules, name)
			}
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b haResourceRow) int { return cmp.Compare(a.VMID, b.VMID) })

	return rows, nil
}

// settingNumber is a setting that holds a whole number, or what PVE takes when it is not set.
func settingNumber(s map[string]string, name string, unset int64) int64 {
	n, err := strconv.ParseInt(s[name], 10, 64)
	if err != nil {
		return unset
	}

	return n
}

// haGuest is a guest asked for by id or name, as high availability names it, with whether it looks after it and how it is set if so.
func haGuest(ctx context.Context, r *registry, guest string) (g guestRef, sid string, settings map[string]string, err error) {
	if g, err = findGuest(ctx, r, guest); err != nil {
		return guestRef{}, "", nil, err
	}
	all, err := haResourceSettings(ctx, r)
	if err != nil {
		return guestRef{}, "", nil, err
	}
	sid = haSID(g)

	return g, sid, all[sid], nil
}

// haNodeRow is how high availability is on one node.
type haNodeRow struct {
	Node   string `json:"node"`
	State  string `json:"state"            jsonschema:"what its local manager is doing: active, idle, wait_for_agent_lock, maintenance, lost_agent_lock and the like"`
	Status string `json:"status,omitempty" jsonschema:"what the node's manager says of itself, in its words"`
}

// haResourceIn are the settings of a guest high availability looks after, as a tool that makes or changes one takes them.
type haResourceIn struct {
	State       string  `json:"state,omitempty"        jsonschema:"what to keep it: started, stopped, disabled (stopped and not moved), or ignored (left alone)"`
	MaxRestart  *int64  `json:"max_restart,omitempty"  jsonschema:"how often to restart it on its node after it fails to start, before moving it; 1 unless given"`
	MaxRelocate *int64  `json:"max_relocate,omitempty" jsonschema:"how often to move it to another node after it fails to start, before giving up on it; 1 unless given"`
	Failback    *bool   `json:"failback,omitempty"     jsonschema:"whether it goes back to the node a rule prefers once that node is up again; true unless given"`
	Comment     *string `json:"comment,omitempty"      jsonschema:"what it is for; empty takes it away"`
}

// settings are the settings given, by PVE's names, and those to take away.
func (in haResourceIn) settings() (set map[string]string, drop []string, err error) {
	set = map[string]string{}
	if in.State != "" {
		if !slices.Contains(haStates, in.State) {
			return nil, nil, fmt.Errorf("state %q is not one high availability keeps a guest in: %s", in.State, strings.Join(haStates, ", "))
		}
		set["state"] = in.State
	}
	for name, n := range map[string]*int64{"max_restart": in.MaxRestart, "max_relocate": in.MaxRelocate} {
		if n == nil {
			continue
		}
		if *n < 0 || *n > 10 {
			return nil, nil, fmt.Errorf("%s is from 0 to 10, not %d", name, *n)
		}
		set[name] = strconv.FormatInt(*n, 10)
	}
	if in.Failback != nil {
		set["failback"] = flagText(*in.Failback)
	}
	if in.Comment != nil {
		if c := strings.TrimSpace(*in.Comment); c != "" {
			set["comment"] = c
		} else {
			drop = append(drop, "comment")
		}
	}

	return set, drop, nil
}

// flagText is a yes or a no as PVE writes one.
func flagText(b bool) string {
	if b {
		return "1"
	}

	return "0"
}

func registerHATools(r *registry) {
	type haStatusOut struct {
		Quorate bool        `json:"quorate"           jsonschema:"whether the cluster is quorate: high availability acts only while it is"`
		Armed   string      `json:"armed,omitempty"   jsonschema:"armed while it acts on a node that fails, standby while it has nothing to act on, disarming or disarmed while it is held off, which ha_disarm and ha_arm switch"`
		Manager string      `json:"manager,omitempty" jsonschema:"the node whose manager decides for the cluster, and what it says of itself; none until a guest is looked after"`
		Nodes   []haNodeRow `json:"nodes"             jsonschema:"each node's local manager, by name"`
		Guests  int         `json:"guests"            jsonschema:"how many guests it looks after, which ha_resource_list lists"`
		Note    string      `json:"note,omitempty"    jsonschema:"what is wrong, when something is"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "ha_status",
		Description: "Say how high availability is: whether the cluster is quorate, which node's manager decides, what each node's manager is doing, whether it is armed, and how many guests it looks after.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, haStatusOut, error) {
		out := haStatusOut{Nodes: []haNodeRow{}}
		res, err := r.pve.GetClusterHaStatusCurrent(ctx)
		if err != nil {
			return nil, out, fmt.Errorf("reading high availability's state: %w", err)
		}

		for _, e := range res.Answer {
			out.Armed = cmp.Or(out.Armed, e.ArmedState)
			switch {
			case e.Id == "quorum":
				out.Quorate = bool(e.Quorate)
			case e.Id == "master":
				out.Manager = e.Status
			case strings.HasPrefix(e.Id, "lrm:"):
				out.Nodes = append(out.Nodes, haNodeRow{Node: e.Node, State: e.State, Status: e.Status})
			case e.Sid != "":
				out.Guests++
			}
		}
		sortedBy(out.Nodes, func(n haNodeRow) string { return n.Node })
		if !out.Quorate {
			out.Note = "the cluster is not quorate, and high availability does nothing until it is"
		}

		return nil, out, nil
	})

	type haResourceListOut struct {
		Guests []haResourceRow `json:"guests" jsonschema:"the guests it looks after, by id"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "ha_resource_list",
		Description: "List the guests high availability looks after: what it is to keep each, how it is now and where, how often it is restarted or moved when it fails, and the rules that name it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpregistry.PageIn) (*mcp.CallToolResult, haResourceListOut, error) {
		rows, err := haResourceRows(ctx, r)
		var out haResourceListOut
		out.Guests, out.PageOut = mcpregistry.Page(rows, in)

		return nil, out, err
	})

	type haRuleListOut struct {
		Rules []haRuleRow `json:"rules" jsonschema:"by name"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "ha_rule_list",
		Description: "List high availability's rules of where guests may run: those that keep guests to some nodes, in order of preference, and those that keep guests together or apart.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpregistry.PageIn) (*mcp.CallToolResult, haRuleListOut, error) {
		rules, err := haRules(ctx, r)
		rows := make([]haRuleRow, 0, len(rules))
		for _, name := range slices.Sorted(maps.Keys(rules)) {
			rows = append(rows, ruleRowOf(rules[name]))
		}
		var out haRuleListOut
		out.Rules, out.PageOut = mcpregistry.Page(rows, in)

		return nil, out, err
	})

	registerHAResourceChanges(r)
	registerHARuleChanges(r)
	registerHAArming(r)
}

// haResourceOut is what a tool that changes a guest high availability looks after answers.
type haResourceOut struct {
	changed
	Guest *haResourceRow `json:"guest,omitempty" jsonschema:"the guest as high availability looks after it now; none on a dry run"`
}

// haResourceRowOf is one guest's row as listed now.
func haResourceRowOf(ctx context.Context, r *registry, sid string) (*haResourceRow, error) {
	rows, err := haResourceRows(ctx, r)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(rows, func(row haResourceRow) bool { return row.SID == sid }); i >= 0 {
		return &rows[i], nil
	}

	return nil, nil //nolint:nilnil // high availability does not look after it, and nothing is wrong
}

func registerHAResourceChanges(r *registry) {
	type haResourceAddIn struct {
		Guest string `json:"guest" jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		haResourceIn
		DryRun bool `json:"dry_run,omitempty" jsonschema:"say what would be done and do nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "ha_resource_add",
		Description: "Have high availability look after a guest: restart it, or move it to another node, when it or its node fails. It is kept as it is now, started if running and stopped if not, unless state is given. A guest it looks after already is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in haResourceAddIn) (*mcp.CallToolResult, haResourceOut, error) {
		out := haResourceOut{Changes: []string{}, DryRun: in.DryRun}
		g, sid, have, err := haGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		if have != nil {
			out.noted("nothing needed doing: high availability looks after %s already, and ha_resource_update changes how", g.named())
			out.Guest, err = haResourceRowOf(ctx, r, sid)

			return nil, out, err
		}
		set, _, err := in.settings()
		if err != nil {
			return nil, out, err
		}
		if set["state"] == "" {
			row, _, rowErr := guestByID(ctx, r, g.VMID)
			if rowErr != nil {
				return nil, out, rowErr
			}
			set["state"] = map[bool]string{true: "started", false: "stopped"}[row.Status == "running"]
		}

		out.did("would have high availability keep %s %s", "had high availability keep %s %s", g.named(), set["state"])
		if in.DryRun {
			return nil, out, nil
		}
		set["sid"] = sid
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/ha/resources", set, nil); err != nil {
			return nil, out, fmt.Errorf("having high availability look after %s: %w", g.named(), err)
		}
		out.Guest, err = haResourceRowOf(ctx, r, sid)

		return nil, out, err
	})

	type haResourceUpdateIn struct {
		Guest string `json:"guest" jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		haResourceIn
		DryRun bool `json:"dry_run,omitempty" jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "ha_resource_update",
		Description: "Change how high availability looks after a guest: what to keep it (started to start it, stopped to stop it), how often to restart or move it when it fails, and whether it goes back to a preferred node. Each change is said with what it was.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in haResourceUpdateIn) (*mcp.CallToolResult, haResourceOut, error) {
		out := haResourceOut{Changes: []string{}, DryRun: in.DryRun}
		g, sid, have, err := haGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		if have == nil {
			return nil, out, fmt.Errorf("high availability does not look after %s: ha_resource_add has it do so", g.named())
		}
		set, drop, err := in.settings()
		if err != nil {
			return nil, out, err
		}

		send, err := out.changesTo(have, set, drop)
		if err != nil {
			return nil, out, err
		}
		if len(send) == 0 {
			out.noted("nothing needed doing: high availability already looks after %s as asked", g.named())
			out.Guest, err = haResourceRowOf(ctx, r, sid)

			return nil, out, err
		}
		if in.DryRun {
			return nil, out, nil
		}
		withDigest(send, have)
		if err := settingsCall(ctx, r.pve, http.MethodPut, "/cluster/ha/resources/"+url.PathEscape(sid), send, nil); err != nil {
			return nil, out, fmt.Errorf("changing how high availability looks after %s: %w", g.named(), err)
		}
		out.Guest, err = haResourceRowOf(ctx, r, sid)

		return nil, out, err
	})

	type haResourceRemoveIn struct {
		Guest   string `json:"guest"             jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"do it: without this the answer says what would go and nothing changes"`
	}
	type haResourceRemoveOut struct {
		removal
		SID string `json:"sid" jsonschema:"the guest as high availability named it"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "ha_resource_remove",
		Description: "Stop high availability looking after a guest: it is no longer restarted or moved when its node fails, and is left running or stopped as it is. Rules that name it no longer do. Without confirm the answer says what would go and changes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in haResourceRemoveIn) (*mcp.CallToolResult, haResourceRemoveOut, error) {
		var out haResourceRemoveOut
		g, sid, have, err := haGuest(ctx, r, in.Guest)
		out.SID = sid
		if err != nil {
			return nil, out, err
		}
		if have == nil {
			return nil, out, fmt.Errorf("high availability does not look after %s", g.named())
		}
		row, err := haResourceRowOf(ctx, r, sid)
		if err != nil {
			return nil, out, err
		}

		out.goes("high availability's care of %s, which it keeps %s", g.named(), cmp.Or(have["state"], "started"))
		if row != nil {
			for _, rule := range row.Rules {
				out.goes("its place in the rule %s, which is removed too where it names no other guest", rule)
			}
		}
		if !in.Confirm {
			out.Note = "nothing was changed: confirm does it"

			return nil, out, nil
		}
		if _, err := r.pve.DeleteClusterHaResourcesBySid(ctx, sid); err != nil {
			return nil, out, fmt.Errorf("stopping high availability looking after %s: %w", g.named(), err)
		}
		out.done()

		return nil, out, nil
	})
}

// haRuleIn are a rule's settings, as a tool that makes or changes one takes them.
type haRuleIn struct {
	Guests   []string `json:"guests,omitempty"   jsonschema:"the guests it names, by id or name; high availability must look after each"`
	Nodes    []string `json:"nodes,omitempty"    jsonschema:"for node-affinity, the nodes to keep them to, each with a priority where wanted: [\"pve1:2\", \"pve2\"]; the highest that is up is used"`
	Affinity string   `json:"affinity,omitempty" jsonschema:"for resource-affinity: positive keeps them on one node, negative on different ones"`
	Strict   *bool    `json:"strict,omitempty"   jsonschema:"for node-affinity, let them run only on its nodes, and not elsewhere when none of them is up"`
	Enabled  *bool    `json:"enabled,omitempty"  jsonschema:"whether it is followed; true unless given"`
	Comment  *string  `json:"comment,omitempty"  jsonschema:"what it is for; empty takes it away"`
}

// settings are the settings given, by PVE's names, and those to take away. A guest or node that is not there is refused here, where PVE would take
// it.
func (in haRuleIn) settings(ctx context.Context, r *registry) (set map[string]string, drop []string, err error) {
	set = map[string]string{}
	if len(in.Guests) > 0 {
		sids := make([]string, 0, len(in.Guests))
		for _, guest := range in.Guests {
			g, err := findGuest(ctx, r, guest)
			if err != nil {
				return nil, nil, err
			}
			sids = append(sids, haSID(g))
		}
		slices.Sort(sids)
		set["resources"] = strings.Join(slices.Compact(sids), ",")
	}
	if len(in.Nodes) > 0 {
		res, err := r.pve.GetNodes(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("listing the nodes: %w", err)
		}
		nodes := make([]string, 0, len(in.Nodes))
		for _, n := range in.Nodes {
			name, priority, _ := strings.Cut(strings.TrimSpace(n), ":")
			if !slices.ContainsFunc(res.Answer, func(have pve.GetNodesAnswer) bool { return have.Node == name }) {
				return nil, nil, fmt.Errorf("there is no node %q in the cluster", name)
			}
			if _, err := strconv.ParseUint(priority, 10, 32); priority != "" && err != nil {
				return nil, nil, fmt.Errorf("%s's priority %q is not a whole number", name, priority)
			}
			nodes = append(nodes, strings.TrimSpace(n))
		}
		set["nodes"] = strings.Join(nodes, ",")
	}
	if in.Affinity != "" {
		if in.Affinity != "positive" && in.Affinity != "negative" {
			return nil, nil, fmt.Errorf("affinity is positive or negative, not %q", in.Affinity)
		}
		set["affinity"] = in.Affinity
	}
	if in.Strict != nil {
		set["strict"] = flagText(*in.Strict)
	}
	if in.Enabled != nil {
		set["disable"] = flagText(!*in.Enabled)
	}
	if in.Comment != nil {
		if c := strings.TrimSpace(*in.Comment); c != "" {
			set["comment"] = c
		} else {
			drop = append(drop, "comment")
		}
	}

	return set, drop, nil
}

// haRuleOut is what a tool that makes or changes a rule answers.
type haRuleOut struct {
	changed
	Rule *haRuleRow `json:"rule,omitempty" jsonschema:"the rule as it is now; none on a dry run"`
}

// haRuleOf is a rule's settings as they are now, or none when there is no such rule.
func haRuleOf(ctx context.Context, r *registry, name string) (map[string]string, error) {
	rules, err := haRules(ctx, r)
	if err != nil {
		return nil, err
	}

	return rules[name], nil
}

// ruleNamed is a rule's settings, and an error naming the rules there are when there is no such rule.
func ruleNamed(ctx context.Context, r *registry, name string) (map[string]string, error) {
	rules, err := haRules(ctx, r)
	if err != nil {
		return nil, err
	}
	if s, ok := rules[name]; ok {
		return s, nil
	}

	return nil, fmt.Errorf("there is no rule %q: there are %s", name, cmp.Or(strings.Join(slices.Sorted(maps.Keys(rules)), ", "), "none"))
}

// ruleAnswered is a rule as listed now, for an answer.
func ruleAnswered(ctx context.Context, r *registry, name string) (*haRuleRow, error) {
	s, err := haRuleOf(ctx, r, name)
	if err != nil || s == nil {
		return nil, err
	}
	row := ruleRowOf(s)

	return &row, nil
}

func registerHARuleChanges(r *registry) {
	type haRuleCreateIn struct {
		Rule string `json:"rule" jsonschema:"its name: letters, digits, dashes and underscores"`
		Type string `json:"type" jsonschema:"node-affinity to keep guests to some nodes, resource-affinity to keep guests together or apart"`
		haRuleIn
		DryRun bool `json:"dry_run,omitempty" jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "ha_rule_create",
		Description: "Make a rule of where high availability runs guests: node-affinity keeps them to the nodes named, the highest priority first, and resource-affinity keeps them on one node or on different ones. A rule of that name already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in haRuleCreateIn) (*mcp.CallToolResult, haRuleOut, error) {
		out := haRuleOut{Changes: []string{}, DryRun: in.DryRun}
		name := strings.TrimSpace(in.Rule)
		if !ruleName.MatchString(name) {
			return nil, out, fmt.Errorf("%q is not a rule name PVE takes: letters, digits, dashes and underscores, starting with a letter", name)
		}
		have, err := haRuleOf(ctx, r, name)
		if err != nil {
			return nil, out, err
		}
		if have != nil {
			out.noted("nothing needed doing: the rule %s is already there, and ha_rule_update changes it", name)
			out.Rule, err = ruleAnswered(ctx, r, name)

			return nil, out, err
		}
		set, _, err := in.settings(ctx, r)
		if err != nil {
			return nil, out, err
		}
		switch {
		case in.Type == "node-affinity" && set["nodes"] == "":
			return nil, out, errors.New("a node-affinity rule needs nodes: the nodes to keep its guests to")
		case in.Type == "resource-affinity" && (set["affinity"] == "" || len(splitList(set["resources"])) < 2):
			return nil, out, errors.New("a resource-affinity rule needs affinity, positive or negative, and two guests or more to keep together or apart")
		case in.Type != "node-affinity" && in.Type != "resource-affinity":
			return nil, out, fmt.Errorf("type is node-affinity or resource-affinity, not %q", in.Type)
		case set["resources"] == "":
			return nil, out, errors.New("guests is required: the guests the rule names")
		}

		out.did("would make the %s rule %s, of %s", "made the %s rule %s, of %s", in.Type, name, set["resources"])
		if in.DryRun {
			return nil, out, nil
		}
		set["rule"], set["type"] = name, in.Type
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/ha/rules", set, nil); err != nil {
			return nil, out, fmt.Errorf("making the rule %s: %w", name, err)
		}
		out.Rule, err = ruleAnswered(ctx, r, name)

		return nil, out, err
	})

	type haRuleUpdateIn struct {
		Rule string `json:"rule" jsonschema:"the rule's name, as ha_rule_list gives it"`
		haRuleIn
		DryRun bool `json:"dry_run,omitempty" jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "ha_rule_update",
		Description: "Change a rule of where high availability runs guests: the guests it names, the nodes it keeps them to and their priorities, whether it is strict, and whether it is followed at all. Each change is said with what it was.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in haRuleUpdateIn) (*mcp.CallToolResult, haRuleOut, error) {
		out := haRuleOut{Changes: []string{}, DryRun: in.DryRun}
		have, err := ruleNamed(ctx, r, in.Rule)
		if err != nil {
			return nil, out, err
		}
		set, drop, err := in.settings(ctx, r)
		if err != nil {
			return nil, out, err
		}

		// the guests are compared as a set, as PVE keeps them in the order it was given
		now := maps.Clone(have)
		sids := splitList(now["resources"])
		slices.Sort(sids)
		now["resources"] = strings.Join(sids, ",")
		send, err := out.changesTo(now, set, drop)
		if err != nil {
			return nil, out, err
		}
		if len(send) == 0 {
			out.noted("nothing needed doing: the rule %s is already as asked", in.Rule)
			out.Rule, err = ruleAnswered(ctx, r, in.Rule)

			return nil, out, err
		}
		if in.DryRun {
			return nil, out, nil
		}
		withDigest(send, have)
		send["type"] = have["type"]
		if err := settingsCall(ctx, r.pve, http.MethodPut, "/cluster/ha/rules/"+url.PathEscape(in.Rule), send, nil); err != nil {
			return nil, out, fmt.Errorf("changing the rule %s: %w", in.Rule, err)
		}
		out.Rule, err = ruleAnswered(ctx, r, in.Rule)

		return nil, out, err
	})

	type haRuleDeleteIn struct {
		Rule    string `json:"rule"              jsonschema:"the rule's name, as ha_rule_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type haRuleDeleteOut struct {
		removal
		Rule string `json:"rule" jsonschema:"the rule's name"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "ha_rule_delete",
		Description: "Remove a rule of where high availability runs guests: the guests it named may then run on any node. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in haRuleDeleteIn) (*mcp.CallToolResult, haRuleDeleteOut, error) {
		out := haRuleDeleteOut{Rule: in.Rule}
		have, err := ruleNamed(ctx, r, in.Rule)
		if err != nil {
			return nil, out, err
		}

		row := ruleRowOf(have)
		where := "on one node"
		switch {
		case row.Type == "node-affinity":
			where = "to " + strings.Join(row.Nodes, ", ")
		case row.Affinity == "negative":
			where = "on different nodes"
		}
		out.goes("the %s rule %s, which keeps %s %s", row.Type, row.Rule, have["resources"], where)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if _, err := r.pve.DeleteClusterHaRulesByRule(ctx, in.Rule); err != nil {
			return nil, out, fmt.Errorf("removing the rule %s: %w", in.Rule, err)
		}
		out.done()

		return nil, out, nil
	})
}

// haArmed is whether high availability is armed: armed, standby while it has nothing to act on, disarming, or disarmed.
func haArmed(ctx context.Context, r *registry) (string, error) {
	res, err := r.pve.GetClusterHaStatusCurrent(ctx)
	if err != nil {
		return "", fmt.Errorf("reading high availability's state: %w", err)
	}
	for _, e := range res.Answer {
		if e.ArmedState != "" {
			return e.ArmedState, nil
		}
	}

	return "standby", nil
}

// haSettled waits up to a minute for high availability to reach one of the states wanted, as its manager takes a request in its own time, and is the
// state it is in at the end.
func haSettled(ctx context.Context, r *registry, want ...string) (string, error) {
	deadline := time.Now().Add(time.Minute)
	for {
		now, err := haArmed(ctx, r)
		if err != nil || slices.Contains(want, now) || time.Now().After(deadline) {
			return now, err
		}

		select {
		case <-ctx.Done():
			return now, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func registerHAArming(r *registry) {
	type haArmOut struct {
		changed
		Armed string `json:"armed,omitempty" jsonschema:"armed or disarmed, as it is now; none on a dry run"`
	}
	type haDisarmIn struct {
		Mode   string `json:"resource_mode,omitempty" jsonschema:"what becomes of the guests it looks after: freeze leaves each as it is and lets nothing change it (the default), ignore lets them be started, stopped and moved by hand"`
		DryRun bool   `json:"dry_run,omitempty"       jsonschema:"say what would be done and do nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "ha_disarm",
		Description: "Hold high availability off for the whole cluster, for work on its nodes or network: no guest is restarted or moved, and no node is fenced, until ha_arm. It waits up to a minute for that to take. One already disarmed is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in haDisarmIn) (*mcp.CallToolResult, haArmOut, error) {
		out := haArmOut{Changes: []string{}, DryRun: in.DryRun}
		mode := cmp.Or(in.Mode, "freeze")
		if mode != "freeze" && mode != "ignore" {
			return nil, out, fmt.Errorf("resource_mode is freeze or ignore, not %q", in.Mode)
		}
		now, err := haArmed(ctx, r)
		if err != nil {
			return nil, out, err
		}
		if now == "disarmed" || now == "disarming" {
			out.Armed = now
			out.noted("nothing needed doing: high availability is %s already, and ha_arm arms it", now)

			return nil, out, nil
		}

		out.did("would disarm high availability, with its guests' resource mode %s", "disarmed high availability, with its guests' resource mode %s", mode)
		if in.DryRun {
			return nil, out, nil
		}
		if _, err := r.pve.PostClusterHaStatusDisarmHa(ctx, pve.PostClusterHaStatusDisarmHaRequest{ResourceMode: mode}); err != nil {
			return nil, out, fmt.Errorf("disarming high availability: %w", err)
		}
		if out.Armed, err = haSettled(ctx, r, "disarmed"); err == nil && out.Armed != "disarmed" {
			out.noted("high availability is %s still: it may take a while, and ha_arm is refused until it is disarmed", out.Armed)
		} else {
			out.noted("nothing is restarted or moved when a node fails until ha_arm")
		}

		return nil, out, err
	})

	type haArmIn struct {
		DryRun bool `json:"dry_run,omitempty" jsonschema:"say what would be done and do nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "ha_arm",
		Description: "Arm high availability again after ha_disarm: it takes up its guests again, restarting or moving one whose node fails. One already armed is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in haArmIn) (*mcp.CallToolResult, haArmOut, error) {
		out := haArmOut{Changes: []string{}, DryRun: in.DryRun}
		now, err := haArmed(ctx, r)
		if err != nil {
			return nil, out, err
		}
		if now == "armed" || now == "standby" {
			out.Armed = now
			out.noted("nothing needed doing: high availability is armed already")

			return nil, out, nil
		}

		out.did("would arm high availability", "armed high availability")
		if in.DryRun {
			return nil, out, nil
		}
		// PVE drops a request to arm while it is still disarming
		if now == "disarming" {
			if now, err = haSettled(ctx, r, "disarmed"); err != nil {
				return nil, out, err
			}
			if now != "disarmed" {
				return nil, out, fmt.Errorf("high availability is %s still, and is armed only once it is disarmed: try again shortly", now)
			}
		}
		if _, err := r.pve.PostClusterHaStatusArmHa(ctx); err != nil {
			return nil, out, fmt.Errorf("arming high availability: %w", err)
		}
		out.Armed, err = haSettled(ctx, r, "armed", "standby")

		return nil, out, err
	})
}

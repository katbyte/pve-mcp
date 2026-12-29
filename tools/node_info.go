package tools

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// What a node runs and has: its updates and where they come from, its logs, its certificates, its hardware, what guests it can be given, and how
// busy it, a guest or a storage has been.

// agoOf is how far back a window starts, given as 30m or 2h, or def back when none is given.
func agoOf(given string, def time.Duration) (time.Time, error) {
	if given == "" {
		return time.Now().Add(-def), nil
	}
	d, err := time.ParseDuration(given)
	if err != nil || d <= 0 {
		return time.Time{}, fmt.Errorf("since %q is not a time ago, as 30m or 2h", given)
	}

	return time.Now().Add(-d), nil
}

// updateRow is a package a node has a newer version of to install.
type updateRow struct {
	Package  string `json:"package"`
	From     string `json:"from,omitempty"     jsonschema:"the version installed; none for a package new to it"`
	To       string `json:"to"                 jsonschema:"the version it would be updated to"`
	Title    string `json:"title,omitempty"`
	Origin   string `json:"origin,omitempty"   jsonschema:"where it comes from: Proxmox or Debian"`
	Priority string `json:"priority,omitempty"`
}

// aptRepo is one repository a node takes packages from, in one of its sources files.
type aptRepo struct {
	File       string   `json:"file"`
	Index      int      `json:"index"             jsonschema:"its place in the file, from 0"`
	Enabled    bool     `json:"enabled"`
	Types      []string `json:"types"`
	URIs       []string `json:"uris"`
	Suites     []string `json:"suites"`
	Components []string `json:"components"`
	Comment    string   `json:"comment,omitempty"`
}

// standardRepo is one of the repositories Proxmox offers, by the handle node_repository_set takes.
type standardRepo struct {
	Handle      string `json:"handle"`
	Name        string `json:"name"`
	State       string `json:"state"                 jsonschema:"enabled, disabled, or absent when no sources file has it"`
	Description string `json:"description,omitempty"`
}

// aptSources are a node's repositories as PVE reads them.
type aptSources struct {
	Digest string `json:"digest"`
	Files  []struct {
		Path         string `json:"path"`
		Repositories []struct {
			Types      []string `json:"Types"`
			URIs       []string `json:"URIs"`
			Suites     []string `json:"Suites"`
			Components []string `json:"Components"`
			Enabled    int      `json:"Enabled"`
			Comment    string   `json:"Comment"`
		} `json:"repositories"`
	} `json:"files"`
	Standard []struct {
		Handle      string `json:"handle"`
		Name        string `json:"name"`
		Status      *int   `json:"status"`
		Description string `json:"description"`
	} `json:"standard-repos"`
}

func repositoriesOf(ctx context.Context, r *registry, node string) (repos []aptRepo, standard []standardRepo, digest string, err error) {
	var src aptSources
	if err := readCall(ctx, r.pve, nodeAt(node)+"/apt/repositories", &src); err != nil {
		return nil, nil, "", fmt.Errorf("reading %s's repositories: %w", node, err)
	}
	for _, f := range src.Files {
		for i, rp := range f.Repositories {
			repos = append(repos, aptRepo{File: f.Path, Index: i, Enabled: rp.Enabled == 1, Types: rp.Types, URIs: rp.URIs, Suites: rp.Suites, Components: rp.Components, Comment: strings.TrimSpace(rp.Comment)})
		}
	}
	for _, s := range src.Standard {
		state := "absent"
		if s.Status != nil {
			state = map[bool]string{true: "enabled", false: "disabled"}[*s.Status == 1]
		}
		standard = append(standard, standardRepo{Handle: s.Handle, Name: s.Name, State: state, Description: strings.TrimSpace(s.Description)})
	}

	return repos, standard, src.Digest, nil
}

// isStandard is whether a repository is the standard one of that handle: no-subscription is PVE's own from download.proxmox.com with the
// pve-no-subscription component, ceph-squid-enterprise Ceph Squid's from enterprise.proxmox.com, and so on.
func isStandard(handle string, rp aptRepo) bool {
	release, kind := "pve", "pve-"+handle
	if strings.HasPrefix(handle, "ceph-") {
		parts := strings.SplitN(handle, "-", 3)
		if len(parts) < 3 {
			return false
		}
		release, kind = parts[0]+"-"+parts[1], parts[2]
	}

	return slices.Contains(rp.Components, kind) && slices.ContainsFunc(rp.URIs, func(u string) bool { return strings.HasSuffix(strings.TrimRight(u, "/"), "/debian/"+release) })
}

// certRow is one of the certificates a node serves its API and dashboard with, and the authority's beside it.
type certRow struct {
	File        string   `json:"file"`
	Subject     string   `json:"subject"`
	Issuer      string   `json:"issuer"`
	Names       []string `json:"names,omitempty" jsonschema:"the names and addresses it is good for"`
	NotBefore   string   `json:"not_before"`
	NotAfter    string   `json:"not_after"       jsonschema:"when it runs out"`
	DaysLeft    int64    `json:"days_left"`
	Fingerprint string   `json:"fingerprint"     jsonschema:"its SHA-256 fingerprint, which --fingerprint takes"`
	Key         string   `json:"key,omitempty"   jsonschema:"its key's kind and size, as rsaEncryption 2048"`
}

func certificates(ctx context.Context, r *registry, node string) ([]certRow, error) {
	var raw []struct {
		Filename    string   `json:"filename"`
		Subject     string   `json:"subject"`
		Issuer      string   `json:"issuer"`
		SAN         []string `json:"san"`
		NotBefore   int64    `json:"notbefore"`
		NotAfter    int64    `json:"notafter"`
		Fingerprint string   `json:"fingerprint"`
		KeyType     string   `json:"public-key-type"`
		KeyBits     int64    `json:"public-key-bits"`
	}
	if err := readCall(ctx, r.pve, nodeAt(node)+"/certificates/info", &raw); err != nil {
		return nil, fmt.Errorf("reading %s's certificates: %w", node, err)
	}
	rows := make([]certRow, 0, len(raw))
	for _, c := range raw {
		row := certRow{File: c.Filename, Subject: c.Subject, Issuer: c.Issuer, Names: c.SAN, NotBefore: when(c.NotBefore), NotAfter: when(c.NotAfter), DaysLeft: int64(time.Until(time.Unix(c.NotAfter, 0)).Hours() / 24), Fingerprint: c.Fingerprint}
		if c.KeyType != "" {
			row.Key = strings.TrimSpace(c.KeyType + " " + strconv.FormatInt(c.KeyBits, 10))
		}
		rows = append(rows, row)
	}

	return rows, nil
}

// fingerprintOf is the SHA-256 fingerprint of the first certificate in PEM text, as PVE writes one, or empty when there is none.
func fingerprintOf(text string) string {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return ""
	}
	sum := sha256.Sum256(block.Bytes)
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = fmt.Sprintf("%02X", b)
	}

	return strings.Join(pairs, ":")
}

// pemFrom is what a PEM file holds, for a certificate or its key, refused when the file holds something else.
func pemFrom(path, what string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("the %s file: %w", what, err)
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return "", fmt.Errorf("%s is not a file holding a %s", path, what)
	}
	text, err := os.ReadFile(path) //nolint:gosec // G304: the caller names the file, and only PEM is taken from it
	if err != nil {
		return "", fmt.Errorf("the %s file: %w", what, err)
	}
	if !strings.Contains(string(text), "-----BEGIN ") {
		return "", fmt.Errorf("%s does not hold a %s in PEM, which starts -----BEGIN", path, what)
	}

	return string(text), nil
}

// history is how busy something was over a timeframe: the least, average and most of each of PVE's numbers for it, and each point when asked.
type history struct {
	Timeframe string                    `json:"timeframe"`
	Summary   map[string]historySummary `json:"summary"          jsonschema:"each of PVE's numbers over the timeframe, by its name: cpu as a share of the processors, memory, disk and network in bytes"`
	Points    []map[string]float64      `json:"points,omitempty" jsonschema:"each point, with time as seconds since 1970; only with points"`
	First     string                    `json:"first,omitempty"`
	Last      string                    `json:"last,omitempty"`
}

// historySummary is one number over a timeframe.
type historySummary struct {
	Least   float64 `json:"least"`
	Average float64 `json:"average"`
	Most    float64 `json:"most"`
}

// historyIn is what the history tools take beside what they are of.
type historyIn struct {
	Timeframe string `json:"timeframe,omitempty" jsonschema:"hour, day, week, month, year or decade; the last hour unless given"`
	Most      bool   `json:"most,omitempty"      jsonschema:"each point's highest rather than its average"`
	Points    bool   `json:"points,omitempty"    jsonschema:"give every point too, not only the summary"`
}

func historyAt(ctx context.Context, r *registry, path string, in historyIn) (history, error) {
	frame := cmp.Or(in.Timeframe, "hour")
	out := history{Timeframe: frame, Summary: map[string]historySummary{}}
	if !slices.Contains([]string{"hour", "day", "week", "month", "year", "decade"}, frame) {
		return out, fmt.Errorf("timeframe %q is not hour, day, week, month, year or decade", frame)
	}
	cf := map[bool]string{true: "MAX", false: "AVERAGE"}[in.Most]

	var raw []map[string]json.RawMessage
	if err := readCall(ctx, r.pve, path+"/rrddata?"+url.Values{"timeframe": {frame}, "cf": {cf}}.Encode(), &raw); err != nil {
		return out, fmt.Errorf("reading the history: %w", err)
	}

	sums, counts := map[string]float64{}, map[string]int{}
	var first, last int64
	for _, point := range raw {
		p := map[string]float64{}
		for k, v := range point {
			var f float64
			if json.Unmarshal(v, &f) != nil {
				continue
			}
			p[k] = f
		}
		t := int64(p["time"])
		if len(p) < 2 || t == 0 {
			continue
		}
		if first == 0 || t < first {
			first = t
		}
		last = max(last, t)
		for k, f := range p {
			if k == "time" {
				continue
			}
			s, seen := out.Summary[k]
			if !seen {
				s = historySummary{Least: f, Most: f}
			}
			s.Least, s.Most = min(s.Least, f), max(s.Most, f)
			out.Summary[k] = s
			sums[k] += f
			counts[k]++
		}
		if in.Points {
			out.Points = append(out.Points, p)
		}
	}
	for k, s := range out.Summary {
		s.Average = sums[k] / float64(counts[k])
		out.Summary[k] = s
	}
	if first > 0 {
		out.First, out.Last = when(first), when(last)
	}

	return out, nil
}

func registerNodeInfoTools(r *registry) {
	registerNodeUpdateTools(r)
	registerNodeSubscriptionTools(r)
	registerNodeLogTools(r)
	registerNodeCertificateTools(r)
	registerNodeHardwareTools(r)
	registerHistoryTools(r)
}

func registerNodeUpdateTools(r *registry) {
	type nodeUpdatesIn struct {
		Node       string `json:"node"                 jsonschema:"the node, as node_list names it"`
		Changelogs bool   `json:"changelogs,omitempty" jsonschema:"also say what each update changes, as its changelog says"`
		mcpregistry.PageIn
	}
	type nodeUpdatesOut struct {
		Node       string            `json:"node"`
		Kernel     string            `json:"running_kernel,omitempty" jsonschema:"the kernel it runs now; a newer one installed needs a reboot"`
		Manager    string            `json:"pve_manager,omitempty"    jsonschema:"the Proxmox VE version it runs"`
		Updates    []updateRow       `json:"updates"                  jsonschema:"what it would update, by package, as of the last node_updates_refresh"`
		Proxmox    map[string]string `json:"proxmox"                  jsonschema:"the version of each Proxmox package installed"`
		Changelogs []updateChangelog `json:"changelogs,omitempty"     jsonschema:"on asking, what the updates change, by the source their packages are built from"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_updates",
		Description: "List the packages a node has updates for, as of its last node_updates_refresh, with the versions it has and would get, and the version of each Proxmox package it runs. On asking it says what each update changes, from its changelog.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeUpdatesIn) (*mcp.CallToolResult, nodeUpdatesOut, error) {
		out := nodeUpdatesOut{Node: in.Node, Proxmox: map[string]string{}}
		var updates, versions []map[string]json.RawMessage
		if err := readCall(ctx, r.pve, nodeAt(in.Node)+"/apt/update", &updates); err != nil {
			return nil, out, fmt.Errorf("reading %s's updates: %w", in.Node, err)
		}
		if err := readCall(ctx, r.pve, nodeAt(in.Node)+"/apt/versions", &versions); err != nil {
			return nil, out, fmt.Errorf("reading %s's Proxmox packages: %w", in.Node, err)
		}

		rows := make([]updateRow, 0, len(updates))
		for _, u := range updates {
			s := settingsOf(u)
			rows = append(rows, updateRow{Package: s["Package"], From: s["OldVersion"], To: s["Version"], Title: s["Title"], Origin: s["Origin"], Priority: s["Priority"]})
		}
		sortedBy(rows, func(u updateRow) string { return u.Package })
		for _, v := range versions {
			s := settingsOf(v)
			if s["CurrentState"] == "Installed" {
				out.Proxmox[s["Package"]] = cmp.Or(s["OldVersion"], s["Version"])
			}
			out.Kernel = cmp.Or(out.Kernel, s["RunningKernel"])
			out.Manager = cmp.Or(out.Manager, s["ManagerVersion"])
		}
		out.Updates, out.PageOut = mcpregistry.Page(rows, in.PageIn)
		if in.Changelogs && len(rows) > 0 {
			var err error
			out.Changelogs, err = pendingChangelogs(ctx, r, in.Node)

			return nil, out, err
		}

		return nil, out, nil
	})
	registerNodeUpdateHistory(r)

	type nodeUpdatesRefreshIn struct {
		Node   string `json:"node"              jsonschema:"the node, as node_list names it"`
		Wait   int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to finish, at most 600; 300 unless given, and 0 is the 300"`
		DryRun bool   `json:"dry_run,omitempty" jsonschema:"say what would be done and do nothing"`
	}
	type nodeUpdatesRefreshOut struct {
		changed
		Task    *taskRow `json:"task,omitempty"`
		Updates int      `json:"updates"        jsonschema:"how many packages it has updates for now; node_updates lists them"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "node_updates_refresh",
		Description: "Have a node fetch the lists of what its repositories offer, as apt update does, so node_updates says what it can update. Nothing is installed. A repository it cannot reach, such as the enterprise one without a subscription, fails the task: node_repository_set changes them.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeUpdatesRefreshIn) (*mcp.CallToolResult, nodeUpdatesRefreshOut, error) {
		out := nodeUpdatesRefreshOut{Changes: []string{}, DryRun: in.DryRun}
		if err := nodeInCluster(ctx, r, in.Node); err != nil {
			return nil, out, err
		}
		out.did("would fetch what %s's repositories offer", "fetched what %s's repositories offer", in.Node)
		if in.DryRun {
			return nil, out, nil
		}

		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPost, nodeAt(in.Node)+"/apt/update", map[string]string{}, &upid); err != nil {
			return nil, out, fmt.Errorf("refreshing %s's updates: %w", in.Node, err)
		}
		task, err := followTask(ctx, r, &upid, "refreshing "+in.Node+"'s updates", in.Wait, 5*time.Minute)
		if out.Task = task; err != nil {
			return nil, out, err
		}
		out.stillRunning(task)
		var updates []json.RawMessage
		err = readCall(ctx, r.pve, nodeAt(in.Node)+"/apt/update", &updates)
		out.Updates = len(updates)

		return nil, out, err
	})

	type nodeRepositoryListIn struct {
		Node string `json:"node" jsonschema:"the node, as node_list names it"`
		mcpregistry.PageIn
	}
	type nodeRepositoryListOut struct {
		Node         string         `json:"node"`
		Repositories []aptRepo      `json:"repositories" jsonschema:"each repository in each sources file, in order"`
		Standard     []standardRepo `json:"standard"     jsonschema:"the repositories Proxmox offers, and whether this node has each"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_repository_list",
		Description: "List the repositories a node takes its packages from, in each sources file, and which of those Proxmox offers it has on: enterprise, no-subscription, test, and Ceph's.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeRepositoryListIn) (*mcp.CallToolResult, nodeRepositoryListOut, error) {
		repos, standard, _, err := repositoriesOf(ctx, r, in.Node)
		out := nodeRepositoryListOut{Node: in.Node, Standard: standard}
		out.Repositories, out.PageOut = mcpregistry.Page(repos, in.PageIn)

		return nil, out, err
	})

	type nodeRepositorySetIn struct {
		Node    string   `json:"node"              jsonschema:"the node, as node_list names it"`
		Enable  []string `json:"enable,omitempty"  jsonschema:"repositories Proxmox offers to turn on, by handle as node_repository_list gives it: no-subscription, enterprise, test, ceph-squid-no-subscription; one the node lacks is added"`
		Disable []string `json:"disable,omitempty" jsonschema:"repositories Proxmox offers to turn off, by handle; they stay in their file, turned off"`
		DryRun  bool     `json:"dry_run,omitempty" jsonschema:"say what would change and change nothing"`
	}
	type nodeRepositorySetOut struct {
		changed
		Standard []standardRepo `json:"standard,omitempty" jsonschema:"the repositories Proxmox offers once changed; none on a dry run"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "node_repository_set",
		Description: "Turn the repositories Proxmox offers on or off on a node, by handle: to take updates without a subscription, enable no-subscription and disable enterprise. A repository already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeRepositorySetIn) (*mcp.CallToolResult, nodeRepositorySetOut, error) {
		out := nodeRepositorySetOut{Changes: []string{}, DryRun: in.DryRun}
		if len(in.Enable)+len(in.Disable) == 0 {
			return nil, out, errors.New("give repositories to enable or disable, by handle")
		}
		repos, standard, digest, err := repositoriesOf(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}
		offered := make([]string, 0, len(standard))
		for _, s := range standard {
			offered = append(offered, s.Handle)
		}

		type toggle struct {
			repo aptRepo
			on   bool
		}
		var toggles []toggle
		var adds []string
		for on, asked := range map[bool][]string{true: in.Enable, false: in.Disable} {
			for _, h := range asked {
				switch {
				case !slices.Contains(offered, h):
					return nil, out, fmt.Errorf("%q is not a repository Proxmox offers: there are %s", h, strings.Join(offered, ", "))
				case on && slices.Contains(in.Disable, h):
					return nil, out, fmt.Errorf("%s is both enabled and disabled: do one", h)
				}
				found := false
				for _, rp := range repos {
					if !isStandard(h, rp) {
						continue
					}
					found = true
					if rp.Enabled != on {
						toggles = append(toggles, toggle{repo: rp, on: on})
					}
				}
				if on && !found {
					adds = append(adds, h)
				}
			}
		}
		slices.SortFunc(toggles, func(a, b toggle) int {
			return cmp.Or(cmp.Compare(a.repo.File, b.repo.File), cmp.Compare(a.repo.Index, b.repo.Index))
		})
		slices.Sort(adds)
		for _, t := range toggles {
			verb := map[bool]string{true: "turn on", false: "turn off"}[t.on]
			done := map[bool]string{true: "turned on", false: "turned off"}[t.on]
			out.did("would "+verb+" %s in %s", done+" %s in %s", strings.Join(t.repo.URIs, " ")+" "+strings.Join(t.repo.Components, " "), t.repo.File)
		}
		for _, h := range adds {
			out.did("would add the %s repository", "added the %s repository", h)
		}

		switch {
		case len(out.Changes) == 0:
			out.noted("nothing needed doing: %s's repositories are already as asked", in.Node)
			out.Standard = standard

			return nil, out, nil
		case in.DryRun:
			return nil, out, nil
		}
		path := nodeAt(in.Node) + "/apt/repositories"
		for _, t := range toggles {
			if err := settingsCall(ctx, r.pve, http.MethodPost, path, map[string]any{"path": t.repo.File, "index": t.repo.Index, "enabled": map[bool]int{true: 1, false: 0}[t.on], "digest": digest}, nil); err != nil {
				return nil, out, fmt.Errorf("changing %s's repositories: %w", in.Node, err)
			}
			if _, _, digest, err = repositoriesOf(ctx, r, in.Node); err != nil {
				return nil, out, err
			}
		}
		for _, h := range adds {
			if err := settingsCall(ctx, r.pve, http.MethodPut, path, map[string]string{"handle": h, "digest": digest}, nil); err != nil {
				return nil, out, fmt.Errorf("adding the %s repository to %s: %w", h, in.Node, err)
			}
			if _, _, digest, err = repositoriesOf(ctx, r, in.Node); err != nil {
				return nil, out, err
			}
		}
		_, out.Standard, _, err = repositoriesOf(ctx, r, in.Node)

		return nil, out, err
	})
}

func registerNodeLogTools(r *registry) {
	type nodeJournalIn struct {
		Node     string `json:"node"               jsonschema:"the node, as node_list names it"`
		Since    string `json:"since,omitempty"    jsonschema:"only lines after this long ago, as 30m or 2h; the last hour unless given"`
		Unit     string `json:"unit,omitempty"     jsonschema:"only this service's lines, as pveproxy.service or corosync"`
		Priority string `json:"priority,omitempty" jsonschema:"only lines this grave or graver: emerg, alert, crit, err, warning, notice, info or debug"`
		Kernel   bool   `json:"kernel,omitempty"   jsonschema:"only the kernel's lines"`
		Tail     int    `json:"tail,omitempty"     jsonschema:"the last this many lines, at most 5000; 200 unless given"`
	}
	type nodeJournalOut struct {
		Node  string   `json:"node"`
		Lines []string `json:"lines" jsonschema:"oldest first"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_journal",
		Description: "Show a node's system log, oldest first: what its services, PVE's among them, and its kernel said. Only the last hour's last 200 lines unless since and tail say otherwise; unit and priority narrow it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeJournalIn) (*mcp.CallToolResult, nodeJournalOut, error) {
		out := nodeJournalOut{Node: in.Node, Lines: []string{}}
		since, err := agoOf(in.Since, time.Hour)
		if err != nil {
			return nil, out, err
		}
		// PVE takes a priority by its number, from 0 for emerg
		level := slices.Index([]string{"emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"}, in.Priority)
		if in.Priority != "" && level < 0 {
			return nil, out, fmt.Errorf("priority %q is not emerg, alert, crit, err, warning, notice, info or debug", in.Priority)
		}

		// PVE gives nothing for a count of lines beside a time, so the last lines are kept here
		query := url.Values{"since": {strconv.FormatInt(since.Unix(), 10)}}
		if in.Unit != "" {
			query.Set("unit", in.Unit)
		}
		if level >= 0 {
			query.Set("priority", strconv.Itoa(level))
		}
		if in.Kernel {
			query.Set("kernel", "1")
		}
		var lines []string
		if err := readCall(ctx, r.pve, nodeAt(in.Node)+"/journal?"+query.Encode(), &lines); err != nil {
			return nil, out, fmt.Errorf("reading %s's log: %w", in.Node, err)
		}
		for _, l := range lines {
			if !strings.HasPrefix(l, "-- cursor:") && l != "" {
				out.Lines = append(out.Lines, l)
			}
		}
		out.Lines = out.Lines[max(0, len(out.Lines)-min(cmp.Or(in.Tail, 200), 5000)):]

		return nil, out, nil
	})

	type accessRow struct {
		Time   string `json:"time"`
		Client string `json:"client"          jsonschema:"the address it came from"`
		User   string `json:"user,omitempty"  jsonschema:"who signed in, as user@realm or a token"`
		Method string `json:"method"`
		Path   string `json:"path"`
		Status int64  `json:"status"          jsonschema:"what PVE answered: 200 for done, 401 for not signed in, 403 for not allowed"`
		Bytes  int64  `json:"bytes,omitempty"`
	}
	type nodeAccessLogIn struct {
		Node      string `json:"node"                 jsonschema:"the node, as node_list names it"`
		Since     string `json:"since,omitempty"      jsonschema:"only calls after this long ago, as 30m or 2h; the last hour unless given"`
		User      string `json:"user,omitempty"       jsonschema:"only this user's or token's calls, as alice@pve or alice@pve!ci"`
		Client    string `json:"client,omitempty"     jsonschema:"only calls from this address"`
		Path      string `json:"path,omitempty"       jsonschema:"only calls whose path holds this, as /nodes/pve1/qemu"`
		Method    string `json:"method,omitempty"     jsonschema:"only GET, POST, PUT or DELETE calls"`
		MinStatus int    `json:"min_status,omitempty" jsonschema:"only answers this status or above: 400 for every refusal, 401 for failed sign-ins"`
		Tail      int    `json:"tail,omitempty"       jsonschema:"the last this many calls, at most 1000; 100 unless given"`
	}
	type nodeAccessLogOut struct {
		Node    string      `json:"node"`
		Entries []accessRow `json:"entries" jsonschema:"oldest first"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_access_log",
		Description: "Show who called a node's API and dashboard, from where, what they asked and what PVE answered: to find failed sign-ins, refusals, or what a user or token did. Only the last hour's last 100 calls unless since and tail say otherwise.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeAccessLogIn) (*mcp.CallToolResult, nodeAccessLogOut, error) {
		out := nodeAccessLogOut{Node: in.Node, Entries: []accessRow{}}
		since, err := agoOf(in.Since, time.Hour)
		if err != nil {
			return nil, out, err
		}

		query := url.Values{"since": {strconv.FormatInt(since.Unix(), 10)}, "limit": {strconv.Itoa(min(cmp.Or(in.Tail, 100), 1000))}}
		for k, v := range map[string]string{"auth-id": in.User, "client": in.Client, "path": in.Path, "method": strings.ToUpper(in.Method)} {
			if v != "" {
				query.Set(k, v)
			}
		}
		if in.MinStatus > 0 {
			query.Set("min-status", strconv.Itoa(in.MinStatus))
		}
		var log struct {
			Entries []struct {
				Time   int64  `json:"time"`
				Client string `json:"client"`
				AuthID string `json:"auth-id"`
				Method string `json:"method"`
				URI    string `json:"uri"`
				Status int64  `json:"status"`
				Size   int64  `json:"size"`
			} `json:"entries"`
		}
		if err := readCall(ctx, r.pve, nodeAt(in.Node)+"/access-log?"+query.Encode(), &log); err != nil {
			return nil, out, fmt.Errorf("reading %s's access log: %w", in.Node, err)
		}
		for _, e := range log.Entries {
			out.Entries = append(out.Entries, accessRow{Time: when(e.Time), Client: e.Client, User: e.AuthID, Method: e.Method, Path: e.URI, Status: e.Status, Bytes: e.Size})
		}

		return nil, out, nil
	})
}

func registerNodeCertificateTools(r *registry) {
	type nodeCertificateListIn struct {
		Node string `json:"node" jsonschema:"the node, as node_list names it"`
		mcpregistry.PageIn
	}
	type nodeCertificateListOut struct {
		Node         string    `json:"node"`
		Certificates []certRow `json:"certificates" jsonschema:"the authority's, PVE's own, and one given it, when it has one, which it then serves"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_certificate_list",
		Description: "List the certificates a node serves its API and dashboard with: whom each is for, who signed it, when it runs out, and its fingerprint.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeCertificateListIn) (*mcp.CallToolResult, nodeCertificateListOut, error) {
		rows, err := certificates(ctx, r, in.Node)
		out := nodeCertificateListOut{Node: in.Node}
		out.Certificates, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, err
	})

	type nodeCertificateOut struct {
		changed
		Certificate *certRow `json:"certificate,omitempty" jsonschema:"the one it serves now; none on a dry run"`
	}
	type nodeCertificateUploadIn struct {
		Node            string `json:"node"              jsonschema:"the node, as node_list names it"`
		CertificateFile string `json:"certificate_file"  jsonschema:"a file on this machine holding the certificate in PEM, with the chain after it"`
		KeyFile         string `json:"key_file"          jsonschema:"a file on this machine holding its private key in PEM, kept out of the chat"`
		Replace         bool   `json:"replace,omitempty" jsonschema:"put it in place of one given before"`
		DryRun          bool   `json:"dry_run,omitempty" jsonschema:"say what would be done and do nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "node_certificate_upload",
		Description: "Have a node serve its API and dashboard with a certificate of your own, with its key read from a file and never answered; its web server restarts to take it. The fingerprint changes, so a client that checks it, this server among them, needs the new one.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeCertificateUploadIn) (*mcp.CallToolResult, nodeCertificateOut, error) {
		out := nodeCertificateOut{Changes: []string{}, DryRun: in.DryRun}
		cert, err := pemFrom(in.CertificateFile, "certificate")
		if err != nil {
			return nil, out, err
		}
		key, err := pemFrom(in.KeyFile, "key")
		if err != nil {
			return nil, out, err
		}
		if !strings.Contains(key, "PRIVATE KEY") {
			return nil, out, fmt.Errorf("%s does not hold a private key", in.KeyFile)
		}
		if err := nodeInCluster(ctx, r, in.Node); err != nil {
			return nil, out, err
		}
		rows, err := certificates(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}
		if i := slices.IndexFunc(rows, func(c certRow) bool { return strings.HasSuffix(c.File, "pveproxy-ssl.pem") }); i >= 0 {
			switch {
			case strings.EqualFold(rows[i].Fingerprint, fingerprintOf(cert)):
				out.Certificate = &rows[i]
				out.noted("nothing needed doing: %s serves that certificate already", in.Node)

				return nil, out, nil
			case !in.Replace:
				return nil, out, fmt.Errorf("%s serves a certificate given it already, for %s: replace puts this one in its place", in.Node, rows[i].Subject)
			}
		}

		out.did("would have %s serve the certificate in %s", "had %s serve the certificate in %s", in.Node, in.CertificateFile)
		if in.DryRun {
			return nil, out, nil
		}
		var made certRow
		var raw map[string]json.RawMessage
		if err := settingsCall(ctx, r.pve, http.MethodPost, nodeAt(in.Node)+"/certificates/custom", map[string]any{"certificates": cert, "key": key, "restart": 1, "force": map[bool]int{true: 1, false: 0}[in.Replace]}, &raw); err != nil {
			return nil, out, fmt.Errorf("giving %s the certificate: %w", in.Node, err)
		}
		made.Fingerprint = text(raw["fingerprint"])
		out.Certificate = &made
		if rows, err := certificates(ctx, r, in.Node); err == nil {
			if i := slices.IndexFunc(rows, func(c certRow) bool { return c.Fingerprint == made.Fingerprint }); i >= 0 {
				out.Certificate = &rows[i]
			}
		}
		out.noted("its fingerprint is now %s: a client that checks it needs that", made.Fingerprint)

		return nil, out, nil
	})

	type nodeCertificateRemoveIn struct {
		Node    string `json:"node"              jsonschema:"the node, as node_list names it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type nodeCertificateRemoveOut struct {
		removal
		Node string `json:"node"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "node_certificate_remove",
		Description: "Take away the certificate given a node, so it serves PVE's own again; its web server restarts to take it, and the fingerprint changes back. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeCertificateRemoveIn) (*mcp.CallToolResult, nodeCertificateRemoveOut, error) {
		out := nodeCertificateRemoveOut{Node: in.Node}
		rows, err := certificates(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}
		i := slices.IndexFunc(rows, func(c certRow) bool { return strings.HasSuffix(c.File, "pveproxy-ssl.pem") })
		if i < 0 {
			return nil, out, fmt.Errorf("%s serves PVE's own certificate, and has none given it to remove", in.Node)
		}

		out.goes("the certificate for %s, signed by %s, which %s serves", rows[i].Subject, rows[i].Issuer, in.Node)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, nodeAt(in.Node)+"/certificates/custom", url.Values{"restart": {"1"}}); err != nil {
			return nil, out, fmt.Errorf("removing %s's certificate: %w", in.Node, err)
		}
		out.done()
		if rows, err := certificates(ctx, r, in.Node); err == nil {
			if i := slices.IndexFunc(rows, func(c certRow) bool { return strings.HasSuffix(c.File, "pve-ssl.pem") }); i >= 0 {
				out.Note = "it serves PVE's own again, whose fingerprint is " + rows[i].Fingerprint
			}
		}

		return nil, out, nil
	})
}

func registerNodeHardwareTools(r *registry) {
	type pciRow struct {
		ID         string `json:"id"                 jsonschema:"its address, as a guest's hostpci setting takes it"`
		Class      string `json:"class"`
		Vendor     string `json:"vendor,omitempty"`
		Device     string `json:"device,omitempty"`
		IOMMUGroup int64  `json:"iommu_group"        jsonschema:"devices in one group are passed to a guest together; -1 when the node has no IOMMU on"`
		Mediated   bool   `json:"mediated,omitempty" jsonschema:"whether it can be split among guests"`
	}
	type usbRow struct {
		ID           string `json:"id"                     jsonschema:"vendor:product, as a guest's usb setting takes it"`
		Port         string `json:"port"                   jsonschema:"bus-port, as a guest's usb setting takes it to pass whatever is plugged in there"`
		Manufacturer string `json:"manufacturer,omitempty"`
		Product      string `json:"product,omitempty"`
		Speed        string `json:"speed,omitempty"`
	}
	type nodeHardwareIn struct {
		Node string `json:"node" jsonschema:"the node, as node_list names it"`
	}
	type nodeHardwareOut struct {
		Node string   `json:"node"`
		PCI  []pciRow `json:"pci"  jsonschema:"its PCI devices, by address"`
		USB  []usbRow `json:"usb"  jsonschema:"its USB devices"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_hardware",
		Description: "List a node's PCI and USB devices, with the addresses and ids a guest's settings take to pass one through, and the IOMMU group of each PCI device.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeHardwareIn) (*mcp.CallToolResult, nodeHardwareOut, error) {
		out := nodeHardwareOut{Node: in.Node, PCI: []pciRow{}, USB: []usbRow{}}
		var pci, usb []map[string]json.RawMessage
		if err := readCall(ctx, r.pve, nodeAt(in.Node)+"/hardware/pci", &pci); err != nil {
			return nil, out, fmt.Errorf("listing %s's PCI devices: %w", in.Node, err)
		}
		if err := readCall(ctx, r.pve, nodeAt(in.Node)+"/hardware/usb", &usb); err != nil {
			return nil, out, fmt.Errorf("listing %s's USB devices: %w", in.Node, err)
		}
		for _, p := range pci {
			s := settingsOf(p)
			group, _ := strconv.ParseInt(cmp.Or(s["iommugroup"], "-1"), 10, 64)
			out.PCI = append(out.PCI, pciRow{ID: s["id"], Class: s["class"], Vendor: cmp.Or(s["vendor_name"], s["vendor"]), Device: cmp.Or(s["device_name"], s["device"]), IOMMUGroup: group, Mediated: s["mdev"] == "1"})
		}
		for _, u := range usb {
			s := settingsOf(u)
			out.USB = append(out.USB, usbRow{ID: strings.TrimPrefix(s["vendid"], "0x") + ":" + strings.TrimPrefix(s["prodid"], "0x"), Port: s["busnum"] + "-" + cmp.Or(s["usbpath"], s["port"]), Manufacturer: s["manufacturer"], Product: s["product"], Speed: s["speed"]})
		}
		sortedBy(out.PCI, func(p pciRow) string { return p.ID })
		sortedBy(out.USB, func(u usbRow) string { return u.Port })

		return nil, out, nil
	})

	type cpuModel struct {
		Name   string `json:"name"`
		Vendor string `json:"vendor,omitempty"`
		Custom bool   `json:"custom,omitempty" jsonschema:"one made with cpu_model_create"`
	}
	type nodeCapabilitiesIn struct {
		Node string `json:"node"           jsonschema:"the node, as node_list names it"`
		Arch string `json:"arch,omitempty" jsonschema:"x86_64 or aarch64; x86_64 unless given"`
	}
	type nodeCapabilitiesOut struct {
		Node     string     `json:"node"`
		CPUs     []cpuModel `json:"cpu_models" jsonschema:"what a virtual machine's cpu setting takes on this node"`
		Machines []string   `json:"machines"   jsonschema:"what a virtual machine's machine setting takes on this node, newest first"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_capabilities",
		Description: "List what a virtual machine on a node can be given: the processor models its cpu setting takes, custom ones among them, and the machine types its machine setting takes.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeCapabilitiesIn) (*mcp.CallToolResult, nodeCapabilitiesOut, error) {
		out := nodeCapabilitiesOut{Node: in.Node, CPUs: []cpuModel{}, Machines: []string{}}
		query := ""
		if in.Arch != "" {
			query = "?arch=" + url.QueryEscape(in.Arch)
		}
		var cpus, machines []map[string]json.RawMessage
		if err := readCall(ctx, r.pve, nodeAt(in.Node)+"/capabilities/qemu/cpu"+query, &cpus); err != nil {
			return nil, out, fmt.Errorf("listing %s's processor models: %w", in.Node, err)
		}
		if err := readCall(ctx, r.pve, nodeAt(in.Node)+"/capabilities/qemu/machines"+query, &machines); err != nil {
			return nil, out, fmt.Errorf("listing %s's machine types: %w", in.Node, err)
		}
		for _, c := range cpus {
			s := settingsOf(c)
			out.CPUs = append(out.CPUs, cpuModel{Name: s["name"], Vendor: s["vendor"], Custom: s["custom"] == "1"})
		}
		for _, m := range machines {
			out.Machines = append(out.Machines, text(m["id"]))
		}
		sortedBy(out.CPUs, func(c cpuModel) string { return c.Name })
		slices.SortFunc(out.Machines, func(a, b string) int { return strings.Compare(b, a) })

		return nil, out, nil
	})
}

func registerHistoryTools(r *registry) {
	type nodeHistoryIn struct {
		Node string `json:"node" jsonschema:"the node, as node_list names it"`
		historyIn
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_history",
		Description: "Say how busy a node has been over the last hour, day, week, month, year or decade: the least, average and most of its processors' load, memory, swap, root disk and network, and every point when asked.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeHistoryIn) (*mcp.CallToolResult, history, error) {
		if err := nodeInCluster(ctx, r, in.Node); err != nil {
			return nil, history{}, err
		}
		out, err := historyAt(ctx, r, nodeAt(in.Node), in.historyIn)

		return nil, out, err
	})

	type guestHistoryIn struct {
		Guest string `json:"guest" jsonschema:"the guest's id (100) or its name"`
		historyIn
	}
	add(r, readTool, &mcp.Tool{
		Name:        "guest_history",
		Description: "Say how busy a guest has been over the last hour, day, week, month, year or decade: the least, average and most of its processors' load, memory, disk reads and writes and network, and every point when asked.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestHistoryIn) (*mcp.CallToolResult, history, error) {
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, history{}, err
		}
		out, err := historyAt(ctx, r, nodeAt(g.Node)+"/"+g.Type+"/"+strconv.FormatInt(g.VMID, 10), in.historyIn)

		return nil, out, err
	})

	type storageHistoryIn struct {
		Storage string `json:"storage"        jsonschema:"the storage, as storage_list names it"`
		Node    string `json:"node,omitempty" jsonschema:"the node it is seen from; the first that uses it unless given"`
		historyIn
	}
	add(r, readTool, &mcp.Tool{
		Name:        "storage_history",
		Description: "Say how full a storage has been over the last hour, day, week, month, year or decade, as one node sees it: the least, average and most it held and its size, and every point when asked.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in storageHistoryIn) (*mcp.CallToolResult, history, error) {
		s, err := findStorage(ctx, r, in.Storage)
		if err != nil {
			return nil, history{}, err
		}
		node := in.Node
		if node == "" {
			nodes, nerr := unreportedNodes(ctx, r, s)
			if nerr != nil || len(nodes) == 0 {
				return nil, history{}, cmp.Or(nerr, fmt.Errorf("no node uses %s: give node", in.Storage))
			}
			node = nodes[0]
		}
		out, err := historyAt(ctx, r, nodeAt(node)+"/storage/"+url.PathEscape(s.Storage), in.historyIn)

		return nil, out, err
	})
}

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
	"slices"
	"strings"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Hardware and folders mapped once for the whole cluster, so a guest names a mapping rather than a node's own device or path and can move between
// nodes; and the CPU models made for the cluster's virtual machines.

// mappingKinds are what a mapping maps: a PCI device, a USB device, or a folder shared with guests.
var mappingKinds = []string{"pci", "usb", "dir"}

// mappingRow is a mapping, with each node's device or folder.
type mappingRow struct {
	Kind        string   `json:"kind"                  jsonschema:"pci, usb or dir"`
	ID          string   `json:"id"`
	Description string   `json:"description,omitempty"`
	Map         []string `json:"map"                   jsonschema:"each node's device or folder, as PVE writes it: node=pve1,path=/srv/share"`
	Problems    []string `json:"problems,omitempty"    jsonschema:"what is wrong with it on the node checked, when one was"`
	digest      string
}

func mappings(ctx context.Context, r *registry, kind, check string) ([]mappingRow, error) {
	rows := []mappingRow{}
	for _, k := range mappingKinds {
		if kind != "" && k != kind {
			continue
		}
		at := "/cluster/mapping/" + k
		if check != "" {
			at += "?check-node=" + url.QueryEscape(check)
		}
		var raw []struct {
			ID          string   `json:"id"`
			Description string   `json:"description"`
			Map         []string `json:"map"`
			Error       any      `json:"error"`
			Checks      []struct {
				Message  string `json:"message"`
				Severity string `json:"severity"`
			} `json:"checks"`
		}
		if err := readCall(ctx, r.pve, at, &raw); err != nil {
			return nil, fmt.Errorf("listing the %s mappings: %w", k, err)
		}
		for _, m := range raw {
			row := mappingRow{Kind: k, ID: m.ID, Description: m.Description, Map: m.Map}
			if row.Map == nil {
				row.Map = []string{}
			}
			for _, c := range m.Checks {
				row.Problems = append(row.Problems, c.Severity+": "+c.Message)
			}
			if m.Error != nil && m.Error != "" {
				row.Problems = append(row.Problems, fmt.Sprint(m.Error))
			}
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(a, b mappingRow) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID)) })

	return rows, nil
}

// mappingAt is one mapping, with the digest a change to it sends back, or nil when there is none.
func mappingAt(ctx context.Context, r *registry, kind, id string) (*mappingRow, error) {
	all, err := mappings(ctx, r, kind, "")
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(m mappingRow) bool { return m.ID == id })
	if i < 0 {
		return nil, nil
	}
	var raw map[string]json.RawMessage
	if err := readCall(ctx, r.pve, "/cluster/mapping/"+kind+"/"+url.PathEscape(id), &raw); err != nil {
		return nil, fmt.Errorf("reading the %s mapping %s: %w", kind, id, err)
	}
	all[i].digest = settingsOf(raw)["digest"]

	return &all[i], nil
}

// checkMap refuses a mapping's entry that names no node.
func checkMap(entries []string) error {
	if len(entries) == 0 {
		return errors.New("map is required: each node's device or folder, as node=pve1,path=/srv/share")
	}
	for _, e := range entries {
		if !slices.ContainsFunc(strings.Split(e, ","), func(p string) bool { return strings.HasPrefix(p, "node=") }) {
			return fmt.Errorf("%q names no node: each entry is one node's, as node=pve1,path=/srv/share", e)
		}
	}

	return nil
}

// guestsUsing are the virtual machines whose settings match, by name, and those on a node that is down, whose settings cannot be read.
func guestsUsing(ctx context.Context, r *registry, match func(key, value string) bool) (using, unread []string, err error) {
	rows, err := guestRows(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	for _, g := range rows {
		if g.Type != typeVM {
			continue
		}
		ref := guestRef{VMID: g.VMID, Name: g.Name, Type: g.Type, Node: g.Node}
		if g.Status == "unknown" {
			unread = append(unread, ref.named())

			continue
		}
		config, err := guestConfig(ctx, r.pve, ref)
		if err != nil {
			return nil, nil, err
		}
		for _, k := range slices.Sorted(maps.Keys(config)) {
			if match(k, config[k]) {
				using = append(using, ref.named()+"'s "+k)
			}
		}
	}

	return using, unread, nil
}

// usesMapping is whether a guest's setting names a mapping of that kind.
func usesMapping(kind, id string) func(key, value string) bool {
	prefix := map[string]string{"pci": "hostpci", "usb": "usb", "dir": "virtiofs"}[kind]

	return func(key, value string) bool {
		if !strings.HasPrefix(key, prefix) {
			return false
		}
		for i, part := range strings.Split(value, ",") {
			if part == "mapping="+id || part == "dirid="+id || (kind == "dir" && i == 0 && part == id) {
				return true
			}
		}

		return false
	}
}

// cpuModelRow is a CPU model made for the cluster's virtual machines.
type cpuModelRow struct {
	Name     string            `json:"name"               jsonschema:"its name; a guest takes it as cpu: custom-<name>"`
	Reported string            `json:"reported_model"     jsonschema:"the model it is based on and tells the guest it is"`
	Flags    []string          `json:"flags,omitempty"    jsonschema:"what it turns on (+aes) or off (-pcid) of that model"`
	Settings map[string]string `json:"settings,omitempty" jsonschema:"its other settings by PVE's names: hidden, phys-bits, level and the like"`
}

func cpuModelOf(s map[string]string) cpuModelRow {
	row := cpuModelRow{Name: strings.TrimPrefix(s["cputype"], "custom-"), Reported: cmp.Or(s["reported-model"], "kvm64"), Settings: map[string]string{}}
	for f := range strings.SplitSeq(s["flags"], ";") {
		if f = strings.TrimSpace(f); f != "" {
			row.Flags = append(row.Flags, f)
		}
	}
	for k, v := range s {
		if !slices.Contains([]string{"cputype", "reported-model", "flags", "digest"}, k) {
			row.Settings[k] = v
		}
	}

	return row
}

func cpuModels(ctx context.Context, r *registry) (map[string]map[string]string, error) {
	var raw []map[string]json.RawMessage
	if err := readCall(ctx, r.pve, "/cluster/qemu/custom-cpu-models", &raw); err != nil {
		return nil, fmt.Errorf("listing the CPU models: %w", err)
	}
	all := map[string]map[string]string{}
	for _, m := range raw {
		s := settingsOf(m)
		all[strings.TrimPrefix(s["cputype"], "custom-")] = s
	}

	return all, nil
}

func registerMappingTools(r *registry) {
	type mappingListIn struct {
		Kind  string `json:"kind,omitempty"  jsonschema:"only pci, usb or dir mappings; every kind unless given"`
		Check string `json:"check,omitempty" jsonschema:"also check each on this node: whether its device is there and as it was"`
		mcpregistry.PageIn
	}
	type mappingListOut struct {
		Mappings []mappingRow `json:"mappings" jsonschema:"by kind, then id"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "mapping_list",
		Description: "List the cluster's mappings: a PCI or USB device, or a folder to share with guests, named once for the cluster with each node's own device or path, so a guest given it can move between nodes. With check, whether each is right on that node.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mappingListIn) (*mcp.CallToolResult, mappingListOut, error) {
		var out mappingListOut
		if in.Kind != "" && !slices.Contains(mappingKinds, in.Kind) {
			return nil, out, fmt.Errorf("kind %q is not pci, usb or dir", in.Kind)
		}
		rows, err := mappings(ctx, r, in.Kind, in.Check)
		out.Mappings, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, err
	})

	type mappingOut struct {
		changed
		Mapping *mappingRow `json:"mapping,omitempty" jsonschema:"the mapping once made or changed; none on a dry run"`
	}
	type mappingCreateIn struct {
		Kind          string   `json:"kind"                     jsonschema:"pci, usb or dir"`
		ID            string   `json:"id"                       jsonschema:"its name, which guests are given it by: letters, digits, ., - and _"`
		Map           []string `json:"map"                      jsonschema:"each node's own, as PVE writes it: node=pve1,path=/srv/share for a folder; node=pve1,path=0000:01:00.0,id=10de:2204 for a PCI device; node=pve1,id=0781:5583 for a USB one. node_hardware lists the devices"`
		Description   string   `json:"description,omitempty"`
		Mdev          bool     `json:"mdev,omitempty"           jsonschema:"for pci, a device split into several, each guest given a part"`
		LiveMigration bool     `json:"live_migration,omitempty" jsonschema:"for pci, a device a running guest may move with"`
		DryRun        bool     `json:"dry_run,omitempty"        jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "mapping_create",
		Description: "Map a PCI or USB device, or a folder to share with guests, once for the cluster, with each node's own device or path. A guest is then given it by id: hostpci0 mapping=<id>, usb0 mapping=<id>, virtiofs0 <id>. One with that id and map already is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mappingCreateIn) (*mcp.CallToolResult, mappingOut, error) {
		out := mappingOut{Changes: []string{}, DryRun: in.DryRun}
		switch {
		case !slices.Contains(mappingKinds, in.Kind):
			return nil, out, fmt.Errorf("kind %q is not pci, usb or dir", in.Kind)
		case !accessName.MatchString(in.ID):
			return nil, out, fmt.Errorf("%q is not a name PVE takes for a mapping: letters, digits, ., - and _", in.ID)
		}
		if err := checkMap(in.Map); err != nil {
			return nil, out, err
		}
		have, err := mappingAt(ctx, r, in.Kind, in.ID)
		switch {
		case err != nil:
			return nil, out, err
		case have != nil && slices.Equal(slices.Sorted(slices.Values(have.Map)), slices.Sorted(slices.Values(in.Map))):
			out.Mapping = have
			out.noted("nothing needed doing: the %s mapping %s is already so", in.Kind, in.ID)

			return nil, out, nil
		case have != nil:
			return nil, out, fmt.Errorf("there is a %s mapping %s already, mapped otherwise: mapping_update changes it", in.Kind, in.ID)
		}

		send := map[string]any{"id": in.ID, "map": in.Map}
		if in.Description != "" {
			send["description"] = in.Description
		}
		if in.Kind == "pci" {
			for k, v := range map[string]bool{"mdev": in.Mdev, "live-migration-capable": in.LiveMigration} {
				if v {
					send[k] = "1"
				}
			}
		}
		out.did("would map the %s %s, on %s", "mapped the %s %s, on %s", in.Kind, in.ID, strings.Join(in.Map, "; "))
		if in.DryRun {
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/mapping/"+in.Kind, send, nil); err != nil {
			return nil, out, fmt.Errorf("mapping %s: %w", in.ID, err)
		}
		out.Mapping, err = mappingAt(ctx, r, in.Kind, in.ID)

		return nil, out, err
	})

	type mappingUpdateIn struct {
		Kind        string   `json:"kind"                  jsonschema:"pci, usb or dir"`
		ID          string   `json:"id"`
		Map         []string `json:"map,omitempty"         jsonschema:"each node's own, as mapping_create takes it, in place of what it has"`
		Description *string  `json:"description,omitempty" jsonschema:"its description; an empty one takes it away"`
		DryRun      bool     `json:"dry_run,omitempty"     jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "mapping_update",
		Description: "Change a mapping: each node's device or folder, given whole in place of what it has, or its description.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mappingUpdateIn) (*mcp.CallToolResult, mappingOut, error) {
		out := mappingOut{Changes: []string{}, DryRun: in.DryRun}
		if in.Map == nil && in.Description == nil {
			return nil, out, errors.New("give map or description")
		}
		have, err := mappingAt(ctx, r, in.Kind, in.ID)
		switch {
		case err != nil:
			return nil, out, err
		case have == nil:
			return nil, out, fmt.Errorf("there is no %s mapping %s: mapping_list lists them", in.Kind, in.ID)
		}
		out.Mapping = have

		// PVE takes a change to a mapping only with its map, changed or not
		send := map[string]any{"digest": have.digest, "map": have.Map}
		if in.Map != nil {
			if err := checkMap(in.Map); err != nil {
				return nil, out, err
			}
			if !slices.Equal(slices.Sorted(slices.Values(have.Map)), slices.Sorted(slices.Values(in.Map))) {
				send["map"] = in.Map
				out.did("would map it on %s", "mapped it on %s", strings.Join(in.Map, "; "))
			}
		}
		if in.Description != nil && *in.Description != have.Description {
			if *in.Description == "" {
				send["delete"] = "description"
				out.did("would take away its description", "took away its description")
			} else {
				send["description"] = *in.Description
				out.did("would set its description to %q", "set its description to %q", *in.Description)
			}
		}
		switch {
		case len(out.Changes) == 0:
			out.noted("nothing needed doing: the %s mapping %s is already as asked", in.Kind, in.ID)

			return nil, out, nil
		case in.DryRun:
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPut, "/cluster/mapping/"+in.Kind+"/"+url.PathEscape(in.ID), send, nil); err != nil {
			return nil, out, fmt.Errorf("changing the mapping %s: %w", in.ID, err)
		}
		out.Mapping, err = mappingAt(ctx, r, in.Kind, in.ID)

		return nil, out, err
	})

	type mappingDeleteIn struct {
		Kind    string `json:"kind"              jsonschema:"pci, usb or dir"`
		ID      string `json:"id"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "mapping_delete",
		Description: "Remove a mapping. Refused while a guest is given it. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mappingDeleteIn) (*mcp.CallToolResult, removal, error) {
		var out removal
		have, err := mappingAt(ctx, r, in.Kind, in.ID)
		switch {
		case err != nil:
			return nil, out, err
		case have == nil:
			return nil, out, fmt.Errorf("there is no %s mapping %s: mapping_list lists them", in.Kind, in.ID)
		}
		using, unread, err := guestsUsing(ctx, r, usesMapping(in.Kind, in.ID))
		switch {
		case err != nil:
			return nil, out, err
		case len(using) > 0:
			return nil, out, fmt.Errorf("the mapping %s is given to %s: take it away from them first", in.ID, strings.Join(using, ", "))
		}

		out.goes("the %s mapping %s", in.Kind, in.ID)
		if len(unread) > 0 {
			out.goes("it from %s too, if they have it: their nodes are down and their settings unread", strings.Join(unread, ", "))
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, "/cluster/mapping/"+in.Kind+"/"+url.PathEscape(in.ID), nil); err != nil {
			return nil, out, fmt.Errorf("removing the mapping %s: %w", in.ID, err)
		}
		out.done()

		return nil, out, nil
	})

	type cpuModelListIn struct {
		mcpregistry.PageIn
	}
	type cpuModelListOut struct {
		Models []cpuModelRow `json:"models" jsonschema:"by name"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "cpu_model_list",
		Description: "List the CPU models made for the cluster's virtual machines: the model each is based on and the flags it turns on or off. node_capabilities lists the models a node has itself.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in cpuModelListIn) (*mcp.CallToolResult, cpuModelListOut, error) {
		var out cpuModelListOut
		all, err := cpuModels(ctx, r)
		rows := make([]cpuModelRow, 0, len(all))
		for _, name := range slices.Sorted(maps.Keys(all)) {
			rows = append(rows, cpuModelOf(all[name]))
		}
		out.Models, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, err
	})

	type cpuModelOut struct {
		changed
		Model *cpuModelRow `json:"model,omitempty" jsonschema:"the model once made or changed; none on a dry run"`
	}
	type cpuModelCreateIn struct {
		Name     string            `json:"name"               jsonschema:"its name: letters, digits, - and _; a guest takes it as cpu: custom-<name>"`
		Reported string            `json:"reported_model"     jsonschema:"the model it is based on, as node_capabilities lists them: x86-64-v2-AES, EPYC, Skylake-Server"`
		Flags    []string          `json:"flags,omitempty"    jsonschema:"what to turn on or off of that model: [\"+aes\", \"-pcid\"]"`
		Settings map[string]string `json:"settings,omitempty" jsonschema:"its other settings by PVE's names: hidden, phys-bits, guest-phys-bits, level, hv-vendor-id"`
		DryRun   bool              `json:"dry_run,omitempty"  jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "cpu_model_create",
		Description: "Make a CPU model for the cluster's virtual machines, from a model the nodes have with flags turned on or off, so guests that move between nodes with different processors see the same one. One of that name set that way already is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in cpuModelCreateIn) (*mcp.CallToolResult, cpuModelOut, error) {
		out := cpuModelOut{Changes: []string{}, DryRun: in.DryRun}
		name := strings.TrimPrefix(in.Name, "custom-")
		if !ruleName.MatchString(name) {
			return nil, out, fmt.Errorf("%q is not a name PVE takes for a CPU model: letters, digits, - and _, starting with a letter", in.Name)
		}
		all, err := cpuModels(ctx, r)
		if err != nil {
			return nil, out, err
		}
		send := maps.Clone(in.Settings)
		if send == nil {
			send = map[string]string{}
		}
		send["cputype"], send["reported-model"] = name, in.Reported
		if len(in.Flags) > 0 {
			send["flags"] = strings.Join(in.Flags, ";")
		}
		if have := all[name]; have != nil {
			for k, v := range send {
				if k != "cputype" && have[k] != v {
					return nil, out, fmt.Errorf("there is a CPU model %s already, set otherwise (%s): cpu_model_update changes it", name, k)
				}
			}
			model := cpuModelOf(have)
			out.Model = &model
			out.noted("nothing needed doing: the CPU model %s is already so", name)

			return nil, out, nil
		}

		out.did("would make the CPU model %s, based on %s", "made the CPU model %s, based on %s", name, in.Reported)
		if in.DryRun {
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/qemu/custom-cpu-models", send, nil); err != nil {
			return nil, out, fmt.Errorf("making the CPU model %s: %w", name, err)
		}
		if all, err = cpuModels(ctx, r); err == nil && all[name] != nil {
			model := cpuModelOf(all[name])
			out.Model = &model
		}

		return nil, out, err
	})

	type cpuModelUpdateIn struct {
		Name     string            `json:"name"`
		Reported string            `json:"reported_model,omitempty" jsonschema:"the model it is based on"`
		Flags    []string          `json:"flags,omitempty"          jsonschema:"what to turn on or off, in place of what it has: [\"+aes\"]"`
		Settings map[string]string `json:"settings,omitempty"       jsonschema:"other settings to set, by PVE's names"`
		Remove   []string          `json:"remove,omitempty"         jsonschema:"settings to take away, by name: [\"flags\"]"`
		DryRun   bool              `json:"dry_run,omitempty"        jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "cpu_model_update",
		Description: "Change a CPU model: the model it is based on, its flags, or its other settings. Guests given it see the change when they next start.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in cpuModelUpdateIn) (*mcp.CallToolResult, cpuModelOut, error) {
		out := cpuModelOut{Changes: []string{}, DryRun: in.DryRun}
		name := strings.TrimPrefix(in.Name, "custom-")
		all, err := cpuModels(ctx, r)
		if err != nil {
			return nil, out, err
		}
		have := all[name]
		if have == nil {
			return nil, out, fmt.Errorf("there is no CPU model %s: cpu_model_list lists them", name)
		}
		given := maps.Clone(in.Settings)
		if given == nil {
			given = map[string]string{}
		}
		if in.Reported != "" {
			given["reported-model"] = in.Reported
		}
		if in.Flags != nil {
			given["flags"] = strings.Join(in.Flags, ";")
		}
		path := "/cluster/qemu/custom-cpu-models/" + url.PathEscape(name)
		sent, err := out.changeEntry(ctx, r, "CPU model "+name, path, have, given, in.Remove)
		if err != nil || !sent {
			model := cpuModelOf(have)
			out.Model = &model

			return nil, out, err
		}
		if all, err = cpuModels(ctx, r); err == nil && all[name] != nil {
			model := cpuModelOf(all[name])
			out.Model = &model
		}

		return nil, out, err
	})

	type cpuModelDeleteIn struct {
		Name    string `json:"name"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "cpu_model_delete",
		Description: "Remove a CPU model. Refused while a virtual machine is given it. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in cpuModelDeleteIn) (*mcp.CallToolResult, removal, error) {
		var out removal
		name := strings.TrimPrefix(in.Name, "custom-")
		all, err := cpuModels(ctx, r)
		switch {
		case err != nil:
			return nil, out, err
		case all[name] == nil:
			return nil, out, fmt.Errorf("there is no CPU model %s: cpu_model_list lists them", name)
		}
		using, unread, err := guestsUsing(ctx, r, func(key, value string) bool {
			return key == "cpu" && slices.ContainsFunc(strings.Split(value, ","), func(p string) bool { return p == "custom-"+name || p == "cputype=custom-"+name })
		})
		switch {
		case err != nil:
			return nil, out, err
		case len(using) > 0:
			return nil, out, fmt.Errorf("the CPU model %s is given to %s: give them another first", name, strings.Join(using, ", "))
		}

		out.goes("the CPU model %s", name)
		if len(unread) > 0 {
			out.goes("it from %s too, if they have it: their nodes are down and their settings unread", strings.Join(unread, ", "))
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if err := deleteCall(ctx, r.pve, "/cluster/qemu/custom-cpu-models/"+url.PathEscape(name), nil); err != nil {
			return nil, out, fmt.Errorf("removing the CPU model %s: %w", name, err)
		}
		out.done()

		return nil, out, nil
	})
}

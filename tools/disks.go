package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A node's own disks: how each is and what uses it, and the storage made on them, LVM, LVM-thin, a folder or a ZFS pool, made and taken apart.

// diskRow is one of a node's disks.
type diskRow struct {
	Disk   string `json:"disk"              jsonschema:"its device, as /dev/sdb, which the disk tools take"`
	Model  string `json:"model,omitempty"`
	Serial string `json:"serial,omitempty"`
	Bytes  int64  `json:"size_bytes"`
	Kind   string `json:"kind,omitempty"    jsonschema:"hdd, ssd, nvme or usb"`
	Health string `json:"health,omitempty"  jsonschema:"what its own check says: PASSED or OK when well, UNKNOWN when it cannot say"`
	Wear   string `json:"wearout,omitempty" jsonschema:"for an SSD, how much of its life is left, in per cent"`
	UsedBy string `json:"used_by,omitempty" jsonschema:"what uses it: LVM, ZFS, mounted, partitions and the like; none when it is free"`
	GPT    bool   `json:"gpt"               jsonschema:"whether it has a GPT partition table"`
}

// diskStorageRow is storage made on a node's disks.
type diskStorageRow struct {
	Kind       string   `json:"kind"                   jsonschema:"lvm, lvmthin, directory or zfs, as node_disk_storage_create makes them"`
	Name       string   `json:"name"                   jsonschema:"the volume group, the thin pool, the folder's name under /mnt/pve, or the ZFS pool"`
	Group      string   `json:"volume_group,omitempty" jsonschema:"for a thin pool, the volume group it is in"`
	Bytes      int64    `json:"size_bytes,omitempty"`
	Used       int64    `json:"used_bytes,omitempty"`
	Free       int64    `json:"free_bytes,omitempty"`
	Disks      []string `json:"disks,omitempty"        jsonschema:"the disks or partitions it is on"`
	Path       string   `json:"path,omitempty"`
	Filesystem string   `json:"filesystem,omitempty"`
	Health     string   `json:"health,omitempty"       jsonschema:"for a ZFS pool, ONLINE when well"`
}

func disks(ctx context.Context, r *registry, node string) ([]diskRow, error) {
	var raw []map[string]json.RawMessage
	if err := readCall(ctx, r.pve, nodeAt(node)+"/disks/list", &raw); err != nil {
		return nil, fmt.Errorf("listing %s's disks: %w", node, err)
	}
	rows := make([]diskRow, 0, len(raw))
	for _, d := range raw {
		s := settingsOf(d)
		size, _ := strconv.ParseInt(s["size"], 10, 64)
		row := diskRow{Disk: s["devpath"], Model: s["model"], Serial: s["serial"], Bytes: size, Kind: s["type"], Health: s["health"], UsedBy: s["used"], GPT: s["gpt"] == "1"}
		if w := s["wearout"]; w != "" && w != "N/A" {
			row.Wear = w
		}
		rows = append(rows, row)
	}
	sortedBy(rows, func(d diskRow) string { return d.Disk })

	return rows, nil
}

// freeDisk is a node's disk that nothing uses, or an error saying what does.
func freeDisk(ctx context.Context, r *registry, node, disk string) (diskRow, error) {
	all, err := disks(ctx, r, node)
	if err != nil {
		return diskRow{}, err
	}
	i := slices.IndexFunc(all, func(d diskRow) bool { return d.Disk == disk })
	switch {
	case i < 0:
		return diskRow{}, fmt.Errorf("%s has no disk %s: node_disk_list lists them", node, disk)
	case all[i].UsedBy != "" && all[i].UsedBy != "partitions":
		return all[i], fmt.Errorf("%s on %s is in use, by %s: take that apart first", disk, node, all[i].UsedBy)
	}

	return all[i], nil
}

func diskStorages(ctx context.Context, r *registry, node string) ([]diskStorageRow, error) {
	at := nodeAt(node) + "/disks/"
	type lvmNode struct {
		Name     string    `json:"name"`
		Size     int64     `json:"size"`
		Free     int64     `json:"free"`
		Children []lvmNode `json:"children"`
	}
	var lvm lvmNode
	var thin, dirs []map[string]json.RawMessage
	for path, into := range map[string]any{"lvm": &lvm, "lvmthin": &thin, "directory": &dirs} {
		if err := readCall(ctx, r.pve, at+path, into); err != nil {
			return nil, fmt.Errorf("listing %s's %s storage: %w", node, path, err)
		}
	}

	rows := []diskStorageRow{}
	for _, vg := range lvm.Children {
		row := diskStorageRow{Kind: "lvm", Name: vg.Name, Bytes: vg.Size, Free: vg.Free, Used: vg.Size - vg.Free}
		for _, pv := range vg.Children {
			row.Disks = append(row.Disks, pv.Name)
		}
		rows = append(rows, row)
	}
	for _, t := range thin {
		s := settingsOf(t)
		size, _ := strconv.ParseInt(s["lv_size"], 10, 64)
		used, _ := strconv.ParseInt(s["used"], 10, 64)
		rows = append(rows, diskStorageRow{Kind: "lvmthin", Name: s["lv"], Group: s["vg"], Bytes: size, Used: used, Free: size - used})
	}
	for _, d := range dirs {
		s := settingsOf(d)
		rows = append(rows, diskStorageRow{Kind: "directory", Name: strings.TrimPrefix(s["path"], "/mnt/pve/"), Path: s["path"], Disks: []string{s["device"]}, Filesystem: s["type"]})
	}
	pools, err := zfsPools(ctx, r, node)
	if err != nil {
		return nil, err
	}
	rows = append(rows, pools...)
	slices.SortFunc(rows, func(a, b diskStorageRow) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name)) })

	return rows, nil
}

// zfsPools are a node's ZFS pools.
func zfsPools(ctx context.Context, r *registry, node string) ([]diskStorageRow, error) {
	var raw []map[string]json.RawMessage
	if err := readCall(ctx, r.pve, nodeAt(node)+"/disks/zfs", &raw); err != nil {
		return nil, fmt.Errorf("listing %s's ZFS pools: %w", node, err)
	}
	rows := make([]diskStorageRow, 0, len(raw))
	for _, z := range raw {
		s := settingsOf(z)
		size, _ := strconv.ParseInt(s["size"], 10, 64)
		used, _ := strconv.ParseInt(s["alloc"], 10, 64)
		free, _ := strconv.ParseInt(s["free"], 10, 64)
		rows = append(rows, diskStorageRow{Kind: "zfs", Name: s["name"], Bytes: size, Used: used, Free: free, Health: s["health"]})
	}

	return rows, nil
}

// diskKinds are the kinds of storage made on a node's disks.
var diskKinds = []string{"lvm", "lvmthin", "directory", "zfs"}

func registerDiskTools(r *registry) {
	type smartRow struct {
		Health     string              `json:"health"`
		Attributes []map[string]string `json:"attributes,omitempty" jsonschema:"each attribute the disk reports, as smartctl reads it: name, value, worst, threshold, raw"`
		Text       []string            `json:"text,omitempty"       jsonschema:"what an NVMe or other disk says of itself, line by line"`
	}
	type nodeDiskListIn struct {
		Node   string `json:"node"             jsonschema:"the node, as node_list names it"`
		Unused bool   `json:"unused,omitempty" jsonschema:"only disks nothing uses"`
		Disk   string `json:"disk,omitempty"   jsonschema:"also read this disk's own health report, as /dev/sdb"`
		mcpregistry.PageIn
	}
	type nodeDiskListOut struct {
		Node  string    `json:"node"`
		Disks []diskRow `json:"disks"           jsonschema:"by device"`
		SMART *smartRow `json:"smart,omitempty" jsonschema:"the disk asked about's own health report"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_disk_list",
		Description: "List a node's disks: model, size, kind, health, how worn an SSD is, and what uses each, LVM, ZFS, a mount or partitions. With disk, its own health report too, attribute by attribute.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeDiskListIn) (*mcp.CallToolResult, nodeDiskListOut, error) {
		out := nodeDiskListOut{Node: in.Node}
		rows, err := disks(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}
		if in.Unused {
			rows = slices.DeleteFunc(rows, func(d diskRow) bool { return d.UsedBy != "" })
		}
		if in.Disk != "" {
			var smart struct {
				Health     string                       `json:"health"`
				Attributes []map[string]json.RawMessage `json:"attributes"`
				Text       string                       `json:"text"`
			}
			if err := readCall(ctx, r.pve, nodeAt(in.Node)+"/disks/smart?disk="+url.QueryEscape(in.Disk), &smart); err != nil {
				return nil, out, fmt.Errorf("reading %s's health report: %w", in.Disk, err)
			}
			out.SMART = &smartRow{Health: smart.Health}
			for _, a := range smart.Attributes {
				out.SMART.Attributes = append(out.SMART.Attributes, settingsOf(a))
			}
			if smart.Text != "" {
				out.SMART.Text = strings.Split(strings.TrimRight(smart.Text, "\n"), "\n")
			}
		}
		out.Disks, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, nil
	})

	type nodeDiskStorageListIn struct {
		Node string `json:"node" jsonschema:"the node, as node_list names it"`
		mcpregistry.PageIn
	}
	type nodeDiskStorageListOut struct {
		Node     string           `json:"node"`
		Storages []diskStorageRow `json:"storages" jsonschema:"by kind, then name"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "node_disk_storage_list",
		Description: "List the storage made on a node's own disks: LVM volume groups, LVM-thin pools, folders on a disk of their own, and ZFS pools, with how big and full each is and its health.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeDiskStorageListIn) (*mcp.CallToolResult, nodeDiskStorageListOut, error) {
		rows, err := diskStorages(ctx, r, in.Node)
		out := nodeDiskStorageListOut{Node: in.Node}
		out.Storages, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, err
	})

	type nodeDiskStorageCreateIn struct {
		Node        string   `json:"node"                  jsonschema:"the node, as node_list names it"`
		Kind        string   `json:"kind"                  jsonschema:"lvm, lvmthin, directory or zfs"`
		Name        string   `json:"name"                  jsonschema:"its name, and the storage's when it is added as one"`
		Disks       []string `json:"disks"                 jsonschema:"the disks to make it on, which nothing may use: one, or several for zfs"`
		Filesystem  string   `json:"filesystem,omitempty"  jsonschema:"for directory, ext4 or xfs; ext4 unless given"`
		RAID        string   `json:"raid,omitempty"        jsonschema:"for zfs, how the disks are joined: single, mirror, raid10, raidz, raidz2 or raidz3; single for one disk, mirror for two unless given"`
		Compression string   `json:"compression,omitempty" jsonschema:"for zfs: on, off, lz4 or zstd; on unless given"`
		Ashift      int      `json:"ashift,omitempty"      jsonschema:"for zfs, its sector size as a power of two; 12 unless given"`
		NoStorage   bool     `json:"no_storage,omitempty"  jsonschema:"do not add it as a storage the cluster uses, only make it"`
		Wait        int      `json:"wait,omitempty"        jsonschema:"seconds to wait for it to finish, at most 600; 300 unless given, and 0 is the 300"`
		DryRun      bool     `json:"dry_run,omitempty"     jsonschema:"say what would be made and make nothing"`
	}
	type nodeDiskStorageOut struct {
		changed
		Storage *diskStorageRow `json:"storage,omitempty" jsonschema:"what was made; none on a dry run"`
		Task    *taskRow        `json:"task,omitempty"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "node_disk_storage_create",
		Description: "Make storage on a node's free disks, an LVM volume group, an LVM-thin pool, a folder on a disk of its own, or a ZFS pool, and add it as a storage the cluster uses unless no_storage is given. A disk anything uses is refused. A storage of that name already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeDiskStorageCreateIn) (*mcp.CallToolResult, nodeDiskStorageOut, error) {
		out := nodeDiskStorageOut{Changes: []string{}, DryRun: in.DryRun}
		switch {
		case !slices.Contains(diskKinds, in.Kind):
			return nil, out, fmt.Errorf("kind %q is not lvm, lvmthin, directory or zfs", in.Kind)
		case len(in.Disks) == 0:
			return nil, out, errors.New("give the disks to make it on")
		case in.Kind != "zfs" && len(in.Disks) > 1:
			return nil, out, fmt.Errorf("%s is made on one disk, not %d: zfs takes several", in.Kind, len(in.Disks))
		case !storageName.MatchString(in.Name):
			return nil, out, fmt.Errorf("%q is not a storage name PVE takes: lower-case letters, digits, ., - and _, starting with a letter", in.Name)
		}
		have, err := diskStorages(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}
		if i := slices.IndexFunc(have, func(s diskStorageRow) bool { return s.Kind == in.Kind && s.Name == in.Name }); i >= 0 {
			out.Storage = &have[i]
			out.noted("nothing needed doing: %s has the %s storage %s already", in.Node, in.Kind, in.Name)

			return nil, out, nil
		}
		for _, d := range in.Disks {
			if _, err := freeDisk(ctx, r, in.Node, d); err != nil {
				return nil, out, err
			}
		}

		send := map[string]any{"name": in.Name, "add_storage": map[bool]int{true: 0, false: 1}[in.NoStorage]}
		switch in.Kind {
		case "zfs":
			raid := cmp.Or(in.RAID, map[bool]string{true: "single", false: "mirror"}[len(in.Disks) == 1])
			send["devices"], send["raidlevel"], send["compression"] = strings.Join(in.Disks, ","), raid, cmp.Or(in.Compression, "on")
			send["ashift"] = cmp.Or(in.Ashift, 12)
			out.did("would make the ZFS pool %s (%s) on %s of %s", "made the ZFS pool %s (%s) on %s of %s", in.Name, raid, strings.Join(in.Disks, ", "), in.Node)
		case "directory":
			send["device"], send["filesystem"] = in.Disks[0], cmp.Or(in.Filesystem, "ext4")
			out.did("would make an %s folder %s on %s of %s", "made an %s folder %s on %s of %s", send["filesystem"], in.Name, in.Disks[0], in.Node)
		default:
			send["device"] = in.Disks[0]
			out.did("would make the %s storage %s on %s of %s", "made the %s storage %s on %s of %s", in.Kind, in.Name, in.Disks[0], in.Node)
		}
		if !in.NoStorage {
			out.did("would add it as the storage %s", "added it as the storage %s", in.Name)
		}
		if in.DryRun {
			return nil, out, nil
		}

		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPost, nodeAt(in.Node)+"/disks/"+in.Kind, send, &upid); err != nil {
			return nil, out, fmt.Errorf("making %s on %s: %w", in.Name, in.Node, err)
		}
		if out.Task, err = followTask(ctx, r, &upid, "making "+in.Name, in.Wait, 5*time.Minute); err != nil {
			return nil, out, err
		}
		out.stillRunning(out.Task)
		have, err = diskStorages(ctx, r, in.Node)
		if i := slices.IndexFunc(have, func(s diskStorageRow) bool { return s.Kind == in.Kind && s.Name == in.Name }); i >= 0 {
			out.Storage = &have[i]
		}

		return nil, out, err
	})

	type nodeDiskStorageDeleteIn struct {
		Node      string `json:"node"                 jsonschema:"the node, as node_list names it"`
		Kind      string `json:"kind"                 jsonschema:"lvm, lvmthin, directory or zfs"`
		Name      string `json:"name"                 jsonschema:"its name, as node_disk_storage_list gives it"`
		WipeDisks bool   `json:"wipe_disks,omitempty" jsonschema:"wipe the disks it was on too, so they are free for something else"`
		Wait      int    `json:"wait,omitempty"       jsonschema:"seconds to wait for it to finish, at most 600; 300 unless given, and 0 is the 300"`
		Confirm   bool   `json:"confirm,omitempty"    jsonschema:"take it apart: without this the answer says what would go and removes nothing"`
	}
	type nodeDiskStorageDeleteOut struct {
		removal
		Task *taskRow `json:"task,omitempty"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "node_disk_storage_delete",
		Description: "Take apart storage made on a node's disks, and the storage the cluster uses on it, losing all it holds; with wipe_disks the disks are wiped too. Refused while a guest has a disk on it. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeDiskStorageDeleteIn) (*mcp.CallToolResult, nodeDiskStorageDeleteOut, error) {
		var out nodeDiskStorageDeleteOut
		if !slices.Contains(diskKinds, in.Kind) {
			return nil, out, fmt.Errorf("kind %q is not lvm, lvmthin, directory or zfs", in.Kind)
		}
		have, err := diskStorages(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}
		i := slices.IndexFunc(have, func(s diskStorageRow) bool { return s.Kind == in.Kind && s.Name == in.Name })
		if i < 0 {
			return nil, out, fmt.Errorf("%s has no %s storage %s: node_disk_storage_list lists what it has", in.Node, in.Kind, in.Name)
		}
		s := have[i]

		out.goes("the %s storage %s on %s, and all it holds", s.Kind, s.Name, in.Node)
		switch st, ferr := findStorage(ctx, r, in.Name); {
		case ferr == nil && len(st.Nodes) > 1:
			out.goes("%s from the nodes the storage %s is on", in.Node, st.Storage)
		case ferr == nil:
			out.goes("the storage %s the cluster uses on it", st.Storage)
		case !isMissing(ferr):
			return nil, out, ferr
		}
		if in.WipeDisks && len(s.Disks) > 0 {
			out.goes("what is on %s, wiped", strings.Join(s.Disks, ", "))
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}

		query := url.Values{"cleanup-config": {"1"}, "cleanup-disks": {map[bool]string{true: "1", false: "0"}[in.WipeDisks]}}
		if s.Kind == "lvmthin" {
			query.Set("volume-group", s.Group)
		}
		var upid string
		if err := deleteInto(ctx, r.pve, nodeAt(in.Node)+"/disks/"+in.Kind+"/"+url.PathEscape(in.Name), query, &upid); err != nil {
			return nil, out, fmt.Errorf("taking %s apart: %w", in.Name, err)
		}
		if out.Task, err = followTask(ctx, r, &upid, "taking "+in.Name+" apart", in.Wait, 5*time.Minute); err != nil {
			return nil, out, err
		}
		out.done()

		return nil, out, nil
	})

	type nodeDiskIn struct {
		Node   string `json:"node"              jsonschema:"the node, as node_list names it"`
		Disk   string `json:"disk"              jsonschema:"the disk, as /dev/sdb, as node_disk_list names it"`
		Wait   int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to finish, at most 600; 60 unless given, and 0 is the 60"`
		DryRun bool   `json:"dry_run,omitempty" jsonschema:"say what would be done and do nothing"`
	}
	type nodeDiskOut struct {
		changed
		Disk *diskRow `json:"disk,omitempty" jsonschema:"the disk once done; none on a dry run"`
		Task *taskRow `json:"task,omitempty"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "node_disk_initgpt",
		Description: "Give a node's empty disk a GPT partition table, which some of what is made on a disk needs. A disk anything uses, or that has one already, is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeDiskIn) (*mcp.CallToolResult, nodeDiskOut, error) {
		out := nodeDiskOut{Changes: []string{}, DryRun: in.DryRun}
		d, err := freeDisk(ctx, r, in.Node, in.Disk)
		switch {
		case err != nil:
			return nil, out, err
		case d.GPT:
			out.Disk = &d
			out.noted("nothing needed doing: %s on %s has a GPT partition table already", in.Disk, in.Node)

			return nil, out, nil
		case d.UsedBy != "":
			return nil, out, fmt.Errorf("%s on %s has %s on it: node_disk_wipe empties it first", in.Disk, in.Node, d.UsedBy)
		}

		out.did("would give %s on %s a GPT partition table", "gave %s on %s a GPT partition table", in.Disk, in.Node)
		if in.DryRun {
			return nil, out, nil
		}
		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPost, nodeAt(in.Node)+"/disks/initgpt", map[string]string{"disk": in.Disk}, &upid); err != nil {
			return nil, out, fmt.Errorf("partitioning %s: %w", in.Disk, err)
		}
		if out.Task, err = followTask(ctx, r, &upid, "partitioning "+in.Disk, in.Wait, time.Minute); err != nil {
			return nil, out, err
		}
		after, err := disks(ctx, r, in.Node)
		if i := slices.IndexFunc(after, func(d diskRow) bool { return d.Disk == in.Disk }); i >= 0 {
			out.Disk = &after[i]
		}

		return nil, out, err
	})

	type nodeDiskWipeIn struct {
		Node    string `json:"node"              jsonschema:"the node, as node_list names it"`
		Disk    string `json:"disk"              jsonschema:"the disk or partition, as /dev/sdb, as node_disk_list names it"`
		Wait    int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to finish, at most 600; 60 unless given, and 0 is the 60"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"wipe it: without this the answer says what would go and wipes nothing"`
	}
	type nodeDiskWipeOut struct {
		removal
		Task *taskRow `json:"task,omitempty"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "node_disk_wipe",
		Description: "Wipe a node's disk or partition, its partition table and what is on it, so it is free for something else. A disk in use, by LVM, ZFS or a mount, is refused. PVE lets only root do it, so it needs root's password, as --root-password-file gives it. Without confirm the answer says what would go and wipes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in nodeDiskWipeIn) (*mcp.CallToolResult, nodeDiskWipeOut, error) {
		var out nodeDiskWipeOut
		d, err := freeDisk(ctx, r, in.Node, in.Disk)
		if err != nil {
			return nil, out, err
		}

		out.goes("what is on %s (%s) of %s%s", in.Disk, cmp.Or(d.Model, "a disk"), in.Node, map[bool]string{true: ", its partitions with it", false: ""}[d.UsedBy == "partitions" || d.GPT])
		if !in.Confirm {
			out.Note = "nothing was wiped: confirm wipes it"

			return nil, out, nil
		}
		// PVE takes no token for this, root's own included
		root, err := r.rootHere(ctx)
		if err != nil {
			return nil, out, err
		}
		var upid string
		if err := settingsCall(ctx, root, http.MethodPut, nodeAt(in.Node)+"/disks/wipedisk", map[string]string{"disk": in.Disk}, &upid); err != nil {
			return nil, out, fmt.Errorf("wiping %s: %w", in.Disk, err)
		}
		if out.Task, err = followTask(ctx, r, &upid, "wiping "+in.Disk, in.Wait, time.Minute); err != nil {
			return nil, out, err
		}
		out.done()

		return nil, out, nil
	})
}

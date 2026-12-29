package tools

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// storageUsage is how full a storage is as one node sees it: a storage that is not shared is a different one on every node.
type storageUsage struct {
	Node       string  `json:"node"         jsonschema:"the node"`
	Active     bool    `json:"active"       jsonschema:"whether the node can reach it now"`
	TotalBytes int64   `json:"total_bytes"  jsonschema:"how big it is, in bytes"`
	UsedBytes  int64   `json:"used_bytes"   jsonschema:"how much is used, in bytes"`
	Percent    float64 `json:"used_percent" jsonschema:"how full it is, in per cent"`
}

// storageRow is a storage as the cluster is set up to use it, and how full it is on each node.
type storageRow struct {
	Storage     string         `json:"storage"               jsonschema:"the storage's name"`
	Type        string         `json:"type"                  jsonschema:"what kind it is: dir, lvmthin, zfspool, nfs, cifs, rbd, pbs for a Proxmox Backup Server and the like"`
	Content     []string       `json:"content"               jsonschema:"what it holds: images and rootdir for guests' disks, backup, iso, vztmpl for container templates, snippets, import"`
	Shared      bool           `json:"shared"                jsonschema:"whether every node sees the same storage; one that is not is a different one on each node"`
	Enabled     bool           `json:"enabled"               jsonschema:"whether it is in use; a disabled storage is kept in the setup and not used"`
	Nodes       []string       `json:"nodes"                 jsonschema:"the only nodes that use it; every node when empty"`
	Path        string         `json:"path,omitempty"        jsonschema:"where it is on a node, for a storage kept in a folder"`
	Server      string         `json:"server,omitempty"      jsonschema:"the server it is on, for a storage across the network, a Proxmox Backup Server among them"`
	Port        int64          `json:"port,omitempty"        jsonschema:"the server's port, when not the usual"`
	Datastore   string         `json:"datastore,omitempty"   jsonschema:"for a Proxmox Backup Server, the datastore on it the backups go to"`
	Namespace   string         `json:"namespace,omitempty"   jsonschema:"for a Proxmox Backup Server, the namespace in the datastore; the datastore's top when empty"`
	Fingerprint string         `json:"fingerprint,omitempty" jsonschema:"for a Proxmox Backup Server, its certificate's fingerprint, which a pbs MCP server takes to trust it"`
	Keep        string         `json:"keep,omitempty"        jsonschema:"which backups it keeps when they are pruned, e.g. keep-last=3,keep-daily=7"`
	Usage       []storageUsage `json:"usage"                 jsonschema:"how full it is on each node that uses it"`
}

// list is a setting PVE writes as names joined by commas, sorted, and empty rather than null.
func list(s string) []string {
	out := []string{}
	for part := range strings.SplitSeq(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	slices.Sort(out)

	return out
}

// storageRows are the cluster's storages with how full each is on every node.
func storageRows(ctx context.Context, r *registry) ([]storageRow, error) {
	configs, err := r.pve.GetStorage(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the storages: %w", err)
	}
	res, err := r.pve.GetClusterResources(ctx, pve.GetClusterResourcesOptions{Type: "storage"})
	if err != nil {
		return nil, fmt.Errorf("reading how full the storages are: %w", err)
	}

	usage := map[string][]storageUsage{}
	for _, s := range res.Answer {
		usage[s.Storage] = append(usage[s.Storage], storageUsage{
			Node: s.Node, Active: s.Status == "available", TotalBytes: s.Maxdisk, UsedBytes: s.Disk, Percent: percent(s.Disk, s.Maxdisk),
		})
	}

	rows := make([]storageRow, 0, len(configs.Answer))
	for _, c := range configs.Answer {
		row := storageRow{
			Storage: c.Storage, Type: c.Type, Content: list(c.Content), Shared: bool(c.Shared), Enabled: !bool(c.Disable), Nodes: list(c.Nodes),
			Path: c.Path, Server: c.Server, Port: c.Port, Datastore: c.Datastore, Namespace: c.Namespace, Fingerprint: c.Fingerprint,
			Keep: c.PruneBackups, Usage: usage[c.Storage],
		}
		if row.Usage == nil {
			row.Usage = []storageUsage{}
		}
		// a storage on another server is the same one from every node, whether or not it is marked shared
		if row.Type == "pbs" || row.Type == "nfs" || row.Type == "cifs" || row.Type == "rbd" || row.Type == "cephfs" || row.Type == "iscsi" {
			row.Shared = true
		}
		sortedBy(row.Usage, func(u storageUsage) string { return u.Node })
		rows = append(rows, row)
	}
	sortedBy(rows, func(s storageRow) string { return s.Storage })

	return rows, nil
}

// backupRow is a backup as a storage holds it, named as Proxmox Backup Server names it, so pbs-mcp can be asked about the same one.
type backupRow struct {
	Storage     string `json:"storage"               jsonschema:"the storage it is on"`
	VolID       string `json:"volid"                 jsonschema:"its id on the storage, storage:backup/..."`
	BackupType  string `json:"backup_type"           jsonschema:"vm for a virtual machine's, ct for a container's"`
	BackupID    string `json:"backup_id"             jsonschema:"the guest's id, as text"`
	BackupTime  string `json:"backup_time"           jsonschema:"when it was taken"`
	SizeBytes   int64  `json:"size_bytes"            jsonschema:"how big it is, in bytes"`
	Format      string `json:"format,omitempty"      jsonschema:"how it is kept: pbs-vm and pbs-ct on a Proxmox Backup Server, vma.zst, tar.zst and the like in a file"`
	Notes       string `json:"notes,omitempty"       jsonschema:"the notes written for it"`
	Protected   bool   `json:"protected"             jsonschema:"whether it is kept from being pruned or removed"`
	Encrypted   bool   `json:"encrypted"             jsonschema:"whether it is encrypted"`
	Verified    string `json:"verified,omitempty"    jsonschema:"how its last check on a Proxmox Backup Server went: ok or failed; none when never checked"`
	Server      string `json:"server,omitempty"      jsonschema:"for one on a Proxmox Backup Server, the server"`
	Datastore   string `json:"datastore,omitempty"   jsonschema:"for one on a Proxmox Backup Server, its datastore"`
	Namespace   string `json:"namespace,omitempty"   jsonschema:"for one on a Proxmox Backup Server, its namespace; the datastore's top when empty"`
	Node        string `json:"node,omitempty"        jsonschema:"for one on a storage that is not shared, the node it is on"`
	AgeSeconds  int64  `json:"age_seconds"           jsonschema:"how long ago it was taken, in seconds"`
	VerifyUPID  string `json:"verify_upid,omitempty" jsonschema:"the task that last checked it, on the Proxmox Backup Server"`
	backupStamp int64
}

// backupOf is a backup from a storage's list of what it holds.
func backupOf(s storageRow, node string, item pve.GetNodesByNodeStorageByStorageContentAnswer, now time.Time) backupRow {
	b := backupRow{
		Storage: s.Storage, VolID: item.Volid, SizeBytes: item.Size, Format: item.Format, Notes: item.Notes, Protected: bool(item.Protected),
		Encrypted: item.Encrypted != "", BackupID: strconv.FormatInt(item.Vmid, 10), backupStamp: item.Ctime,
	}
	if s.Type == "pbs" {
		b.Server, b.Datastore, b.Namespace = s.Server, s.Datastore, s.Namespace
	}
	if !s.Shared {
		b.Node = node
	}
	if v := item.Verification; v != nil {
		b.Verified, b.VerifyUPID = v.State, v.Upid
	}

	// a backup's kind is in its id: storage:backup/vm/100/... on a Proxmox Backup Server, storage:backup/vzdump-qemu-100-... in a file
	_, path, _ := strings.Cut(item.Volid, ":")
	path = strings.TrimPrefix(path, "backup/")
	switch {
	case strings.HasPrefix(path, "vm/"), strings.HasPrefix(path, "vzdump-qemu-"):
		b.BackupType = "vm"
	case strings.HasPrefix(path, "ct/"), strings.HasPrefix(path, "vzdump-lxc-"), strings.HasPrefix(path, "vzdump-openvz-"):
		b.BackupType = "ct"
	case strings.HasPrefix(path, "host/"):
		b.BackupType = "host"
	default:
		b.BackupType = backupTypeOf(item.Subtype)
	}
	if parts := strings.Split(path, "/"); len(parts) == 3 && b.backupStamp == 0 {
		if t, err := time.Parse(time.RFC3339, parts[2]); err == nil {
			b.backupStamp = t.Unix()
		}
	}
	if item.Vmid == 0 {
		if parts := strings.Split(path, "/"); len(parts) == 3 {
			b.BackupID = parts[1]
		}
	}
	b.BackupTime = when(b.backupStamp)
	if b.backupStamp > 0 {
		b.AgeSeconds = int64(now.Sub(time.Unix(b.backupStamp, 0)).Seconds())
	}

	return b
}

// contentRow is one thing a storage holds.
type contentRow struct {
	VolID     string `json:"volid"                jsonschema:"its id, storage:path, which a guest's configuration and a restore name it by"`
	Content   string `json:"content"              jsonschema:"what it is: images or rootdir for a guest's disk, backup, iso, vztmpl, snippets, import"`
	Format    string `json:"format,omitempty"     jsonschema:"how it is kept: raw, qcow2, subvol, iso, vma.zst, pbs-vm and the like"`
	SizeBytes int64  `json:"size_bytes"           jsonschema:"how big it is, in bytes"`
	UsedBytes int64  `json:"used_bytes,omitempty" jsonschema:"for a disk, how much of it is used, in bytes, where the storage can say"`
	VMID      int64  `json:"vmid,omitempty"       jsonschema:"the guest it belongs to"`
	Created   string `json:"created,omitempty"    jsonschema:"when it was made"`
	Parent    string `json:"parent,omitempty"     jsonschema:"for a disk cloned from a template's, the disk it was cloned from"`
	Node      string `json:"node,omitempty"       jsonschema:"for a storage that is not shared, the node it is on"`
	Notes     string `json:"notes,omitempty"      jsonschema:"the notes written for a backup"`
	Protected bool   `json:"protected,omitempty"  jsonschema:"whether a backup is kept from being pruned or removed"`
}

// unreachedNode is the status PVE answers a call it passes on to another node and cannot reach it with, as while that node's API restarts.
const unreachedNode = 596

// unreached says whether a call failed only because PVE could not reach the node it was for, so a read of many nodes can go on without it.
func unreached(err error) bool { return client.StatusCode(err) == unreachedNode }

// nodesReaching is contentNodes, asking each node itself when the cluster lists none reaching the storage, as for a minute after it is added.
func nodesReaching(ctx context.Context, r *registry, s storageRow, node string) ([]string, error) {
	nodes, err := contentNodes(s, node)
	if err == nil {
		return nodes, nil
	}
	online, err := onlineNodes(ctx, r)
	if err != nil {
		return nil, err
	}

	why := []string{}
	for _, n := range online {
		if len(s.Nodes) > 0 && !slices.Contains(s.Nodes, n) {
			continue
		}
		res, serr := r.pve.GetNodesByNodeStorageByStorageStatus(ctx, n, s.Storage)
		switch {
		case serr != nil:
			why = append(why, fmt.Sprintf("%s: %v", n, serr))
		case !bool(res.Active):
			why = append(why, n+" has it switched off or out of reach")
		default:
			nodes = append(nodes, n)
		}
	}
	switch {
	case len(nodes) == 0:
		return nil, fmt.Errorf("no node can reach storage %s now: %s", s.Storage, cmp.Or(strings.Join(why, "; "), "no node that is up uses it"))
	case s.Shared:
		return nodes[:1], nil
	}

	return nodes, nil
}

// contentNodes are the nodes a storage's content is read from: one that answers for a shared storage, every one that uses it otherwise.
func contentNodes(s storageRow, node string) ([]string, error) {
	if node != "" {
		return []string{node}, nil
	}

	nodes := []string{}
	for _, u := range s.Usage {
		if u.Active {
			nodes = append(nodes, u.Node)
		}
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("no node can reach storage %s now: storage_list says how each sees it", s.Storage)
	}
	if s.Shared {
		return nodes[:1], nil
	}

	return nodes, nil
}

// unreportedNodes are the nodes to read a storage's content from when no node has said yet how it sees it, as just after it is added: those it is
// for, or every node that is up, and one of them for a shared storage.
func unreportedNodes(ctx context.Context, r *registry, s storageRow) ([]string, error) {
	nodes := s.Nodes
	if len(nodes) == 0 {
		up, err := onlineNodes(ctx, r)
		if err != nil {
			return nil, err
		}
		nodes = up
	}
	if s.Shared && len(nodes) > 1 {
		return nodes[:1], nil
	}

	return nodes, nil
}

// findStorage is a storage by name.
func findStorage(ctx context.Context, r *registry, name string) (storageRow, error) {
	rows, err := storageRows(ctx, r)
	if err != nil {
		return storageRow{}, err
	}

	for _, s := range rows {
		if s.Storage == name {
			return s, nil
		}
	}
	names := make([]string, 0, len(rows))
	for _, s := range rows {
		names = append(names, s.Storage)
	}

	return storageRow{}, missing{fmt.Errorf("there is no storage %q: there are %s", name, strings.Join(names, ", "))}
}

func registerStorageTools(r *registry) {
	type storageListIn struct {
		Content string `json:"content,omitempty" jsonschema:"only storages that hold this: backup, images, rootdir, iso, vztmpl, snippets, import"`
		Type    string `json:"type,omitempty"    jsonschema:"only storages of this kind, e.g. pbs"`
		mcpregistry.PageIn
	}
	type storageListOut struct {
		Storages []storageRow `json:"storages"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "storage_list",
		Description: "List the storages the cluster keeps guests' disks, backups and images on: what kind each is, what it holds, which nodes use it, and how full it is on each. For a Proxmox Backup Server it names the server, datastore, namespace and fingerprint, which a pbs MCP server takes.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in storageListIn) (*mcp.CallToolResult, storageListOut, error) {
		rows, err := storageRows(ctx, r)
		if err != nil {
			return nil, storageListOut{}, err
		}
		rows = slices.DeleteFunc(rows, func(s storageRow) bool {
			return (in.Content != "" && !slices.Contains(s.Content, in.Content)) || (in.Type != "" && s.Type != in.Type)
		})

		out := storageListOut{}
		out.Storages, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, nil
	})

	type storageContentIn struct {
		Storage string `json:"storage"           jsonschema:"the storage, by name"`
		Node    string `json:"node,omitempty"    jsonschema:"the node to read it from; every node that uses it when not given, or one for a shared storage"`
		Content string `json:"content,omitempty" jsonschema:"only this kind: images, rootdir, backup, iso, vztmpl, snippets, import"`
		VMID    int64  `json:"vmid,omitempty"    jsonschema:"only what belongs to this guest"`
		mcpregistry.PageIn
	}
	type storageContentOut struct {
		Items []contentRow `json:"items"`
		Note  string       `json:"note,omitempty" jsonschema:"what could not be read: a node PVE could not reach just then"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "storage_content",
		Description: "List what a storage holds, newest first: guests' disks, backups, installer images and container templates, with their size and the guest each belongs to.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in storageContentIn) (*mcp.CallToolResult, storageContentOut, error) {
		s, err := findStorage(ctx, r, strings.TrimSpace(in.Storage))
		if err != nil {
			return nil, storageContentOut{}, err
		}
		nodes, err := nodesReaching(ctx, r, s, in.Node)
		if err != nil {
			return nil, storageContentOut{}, err
		}

		opts := pve.GetNodesByNodeStorageByStorageContentOptions{Content: in.Content}
		if in.VMID > 0 {
			opts.Vmid = &in.VMID
		}
		rows, missed := []contentRow{}, []string{}
		for _, node := range nodes {
			each := client.EachItem(ctx, func(item pve.GetNodesByNodeStorageByStorageContentAnswer) error {
				row := contentRow{
					VolID: item.Volid, Content: item.Content, Format: item.Format, SizeBytes: item.Size, UsedBytes: item.Used, VMID: item.Vmid,
					Created: when(item.Ctime), Parent: item.Parent, Notes: item.Notes, Protected: bool(item.Protected),
				}
				if !s.Shared {
					row.Node = node
				}
				rows = append(rows, row)

				return nil
			})
			if _, err := r.pve.GetNodesByNodeStorageByStorageContent(each, node, s.Storage, opts); err != nil {
				if !unreached(err) || len(nodes) == 1 {
					return nil, storageContentOut{}, fmt.Errorf("listing what %s holds on node %s: %w", s.Storage, node, err)
				}
				missed = append(missed, node)
			}
		}
		slices.SortStableFunc(rows, func(a, b contentRow) int {
			return cmp.Or(strings.Compare(b.Created, a.Created), strings.Compare(a.VolID, b.VolID))
		})

		out := storageContentOut{}
		if len(missed) > 0 {
			out.Note = fmt.Sprintf("PVE could not reach %s just then, so what %s holds there is left out", strings.Join(missed, " or "), s.Storage)
		}
		out.Items, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, nil
	})
}

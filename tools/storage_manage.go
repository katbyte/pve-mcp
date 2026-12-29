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
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Storage of any kind added and changed, what a server offers to add found, files downloaded to a storage, and what a storage holds changed and
// removed: one volume, or the backups its keep settings would prune.

// storageKinds are the kinds of storage PVE takes.
var storageKinds = []string{"btrfs", "cephfs", "cifs", "dir", "esxi", "iscsi", "iscsidirect", "lvm", "lvmthin", "nfs", "nvmeof", "pbs", "rbd", "zfs", "zfspool"}

// storageSecrets are the settings of a storage that are secrets, only ever read from files.
var storageSecrets = []string{"password", "keyring", "encryption-key", "master-pubkey"}

// keepForm is how PVE writes which backups are kept: keep-last=3,keep-daily=7, or keep-all=1.
var keepForm = regexp.MustCompile(`^(keep-(all|last|hourly|daily|weekly|monthly|yearly)=\d+)(,keep-(all|last|hourly|daily|weekly|monthly|yearly)=\d+)*$`)

// secretsIn adds to send the secrets read from their files, by setting name; a password is one line, a key or keyring the whole file.
func (c *changed) secretsIn(send, files map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(files)) {
		file := files[name]
		switch {
		case !slices.Contains(storageSecrets, name):
			return fmt.Errorf("%s is not a secret a storage has: secret_files takes %s", name, strings.Join(storageSecrets, ", "))
		case name == "password":
			if err := c.fromFile(send, name, file); err != nil {
				return err
			}

			continue
		}
		info, err := os.Stat(file)
		if err != nil {
			return fmt.Errorf("the %s file: %w", name, err)
		}
		if !info.Mode().IsRegular() || info.Size() > 64<<10 {
			return fmt.Errorf("%s is not a file holding a %s", file, name)
		}
		text, err := os.ReadFile(file) //nolint:gosec // G304: the caller names the file, and only a key is taken from it
		if err != nil {
			return fmt.Errorf("the %s file: %w", name, err)
		}
		send[name] = strings.TrimSpace(string(text))
		c.did("would set its %s to the one in %s", "set its %s to the one in %s", name, file)
	}

	return nil
}

// noSecrets refuses a secret given among the settings, which would be kept in the chat.
func noSecrets(settings map[string]string) error {
	for _, k := range storageSecrets {
		if _, ok := settings[k]; ok {
			return fmt.Errorf("%s is a secret and is never taken as a setting, as what a tool is given is kept in the chat: give the file holding it in secret_files", k)
		}
	}

	return nil
}

// sameList is a setting given as names joined by commas, written as PVE has it when it names the same ones in another order.
func sameList(have, given map[string]string, names ...string) {
	for _, k := range names {
		if g, ok := given[k]; ok && have[k] != "" && slices.Equal(slices.Sorted(slices.Values(list(g))), slices.Sorted(slices.Values(list(have[k])))) {
			given[k] = have[k]
		}
	}
}

// volumeAt is the storage a volume is on, from its id, and the node to reach it on: the one given, or one that reaches the storage.
func volumeAt(ctx context.Context, r *registry, volid, node string) (storageRow, string, error) {
	name, _, ok := strings.Cut(volid, ":")
	if !ok || name == "" {
		return storageRow{}, "", fmt.Errorf("%q is not a volume's id, which is storage:path, as storage_content gives it", volid)
	}
	s, err := findStorage(ctx, r, name)
	if err != nil {
		return s, "", err
	}
	if node != "" {
		return s, node, nil
	}
	nodes, err := nodesReaching(ctx, r, s, "")
	if err != nil {
		return s, "", err
	}

	return s, nodes[0], nil
}

// volumes is what a storage holds on a node, of one kind or every kind when none is given, by volume id.
func volumes(ctx context.Context, r *registry, node, storage, content string) (map[string]map[string]string, error) {
	at := nodeAt(node) + "/storage/" + url.PathEscape(storage) + "/content"
	if content != "" {
		at += "?content=" + url.QueryEscape(content)
	}
	var raw []map[string]json.RawMessage
	if err := readCall(ctx, r.pve, at, &raw); err != nil {
		return nil, fmt.Errorf("listing what %s holds on %s: %w", storage, node, err)
	}

	return byName(raw, "volid"), nil
}

// bytesOf is a size in words, in the largest unit it is at least one of.
func bytesOf(n int64) string {
	for i, unit := range []string{"TiB", "GiB", "MiB", "KiB"} {
		if size := int64(1) << (10 * (4 - i)); n >= size {
			return strconv.FormatFloat(float64(n)/float64(size), 'f', 1, 64) + " " + unit
		}
	}

	return strconv.FormatInt(n, 10) + " bytes"
}

// notADiskInUse refuses a volume that is a disk its guest still has.
func notADiskInUse(ctx context.Context, r *registry, v map[string]string) error {
	if v["vmid"] == "" || (v["content"] != "images" && v["content"] != "rootdir") {
		return nil
	}
	g, err := findGuest(ctx, r, v["vmid"])
	switch {
	case errors.Is(err, errNoGuest):
		return nil
	case err != nil:
		return err
	}
	config, err := guestConfig(ctx, r.pve, g)
	if err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(config)) {
		if volid, _, _ := strings.Cut(config[k], ","); volid == v["volid"] {
			return fmt.Errorf("%s is %s's %s: guest_config_set with remove takes it away from the guest, which removes it", volid, g.named(), k)
		}
	}

	return nil
}

// contentOf is what a file to download is by its name: an installer image, a container template, or a disk image to import.
func contentOf(filename string) string {
	switch {
	case strings.HasSuffix(filename, ".iso"), strings.HasSuffix(filename, ".img"):
		return "iso"
	case strings.Contains(filename, ".tar"):
		return "vztmpl"
	default:
		return "import"
	}
}

func registerStorageManageTools(r *registry) {
	type storageAddIn struct {
		Name        string            `json:"name"                   jsonschema:"the storage's name: lower-case letters, digits, dots, dashes and underscores, starting with a letter"`
		Type        string            `json:"type"                   jsonschema:"its kind: dir, nfs, cifs, lvm, lvmthin, zfspool, btrfs, iscsi, pbs, cephfs, rbd, esxi and the like"`
		Settings    map[string]string `json:"settings"               jsonschema:"its settings by PVE's own names, as it writes them: {\"path\": \"/srv/iso\", \"content\": \"iso,vztmpl\"}, {\"server\": \"192.0.2.50\", \"export\": \"/tank/pve\", \"content\": \"backup\"}; nodes limits it to those nodes"`
		SecretFiles map[string]string `json:"secret_files,omitempty" jsonschema:"its secrets, each the full path of a file holding it, read and never answered: password, keyring, encryption-key, master-pubkey"`
		DryRun      bool              `json:"dry_run,omitempty"      jsonschema:"say what would be done and do nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "storage_add",
		Description: "Add a storage of any kind, by PVE's own settings for it: a folder, an NFS or SMB share, an LVM volume group or thin pool, a ZFS pool, an iSCSI target, a Proxmox Backup Server and the rest. storage_scan finds what a server offers. Secrets are read from files and never answered. A storage of that name and kind with those settings already is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in storageAddIn) (*mcp.CallToolResult, storageAddOut, error) {
		out := storageAddOut{Changes: []string{}, DryRun: in.DryRun}
		switch {
		case !storageName.MatchString(in.Name):
			return nil, out, fmt.Errorf("%q is not a name PVE takes for a storage: lower-case letters, digits, dots, dashes and underscores, starting with a letter", in.Name)
		case !slices.Contains(storageKinds, in.Type):
			return nil, out, fmt.Errorf("%q is not a kind of storage PVE has: %s", in.Type, strings.Join(storageKinds, ", "))
		}
		if err := noSecrets(in.Settings); err != nil {
			return nil, out, err
		}

		if have, err := entryIn(ctx, r, "/storage", "storage", in.Name); err != nil {
			return nil, out, err
		} else if have != nil {
			sameList(have, in.Settings, "content", "nodes")
			differ := []string{}
			for k, v := range in.Settings {
				if have[k] != v {
					differ = append(differ, k)
				}
			}
			if have["type"] != in.Type || len(differ) > 0 {
				slices.Sort(differ)

				return nil, out, fmt.Errorf("there is a storage named %s already, of kind %s, set otherwise (%s): storage_update changes it", in.Name, have["type"], strings.Join(differ, ", "))
			}
			s, err := findStorage(ctx, r, in.Name)
			out.Storage = &s
			out.noted("nothing needed doing: %s is already a %s storage set that way", in.Name, in.Type)

			return nil, out, err
		}

		send := maps.Clone(in.Settings)
		if send == nil {
			send = map[string]string{}
		}
		send["storage"], send["type"] = in.Name, in.Type
		out.did("would add the %s storage %s", "added the %s storage %s", in.Type, in.Name)
		if err := out.secretsIn(send, in.SecretFiles); err != nil {
			return nil, out, err
		}
		if in.DryRun {
			return nil, out, nil
		}
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/storage", send, nil); err != nil {
			return nil, out, fmt.Errorf("adding the storage %s: %w", in.Name, err)
		}
		err := reached(ctx, r, &out, in.Name)

		return nil, out, err
	})

	type storageUpdateIn struct {
		Storage     string            `json:"storage"                jsonschema:"the storage, by name"`
		Settings    map[string]string `json:"settings,omitempty"     jsonschema:"the settings to set, by PVE's own names: {\"content\": \"backup,iso\", \"prune-backups\": \"keep-last=3\", \"disable\": \"1\"}"`
		Remove      []string          `json:"remove,omitempty"       jsonschema:"settings to take away, by name: [\"nodes\"] for every node to use it"`
		SecretFiles map[string]string `json:"secret_files,omitempty" jsonschema:"secrets to set, each the full path of a file holding it, read and never answered: password, keyring, encryption-key, master-pubkey"`
		DryRun      bool              `json:"dry_run,omitempty"      jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "storage_update",
		Description: "Change a storage's settings, by PVE's own names: what it holds, the nodes that use it, which backups it keeps, turning it off and on, and the like. What makes it the storage it is, its kind, path or server, does not change. Secrets are read from files and never answered.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in storageUpdateIn) (*mcp.CallToolResult, storageAddOut, error) {
		out := storageAddOut{Changes: []string{}, DryRun: in.DryRun}
		if err := noSecrets(in.Settings); err != nil {
			return nil, out, err
		}
		have, err := entryIn(ctx, r, "/storage", "storage", in.Storage)
		switch {
		case err != nil:
			return nil, out, err
		case have == nil:
			_, ferr := findStorage(ctx, r, in.Storage)

			return nil, out, ferr
		case len(in.Settings) == 0 && len(in.Remove) == 0 && len(in.SecretFiles) == 0:
			return nil, out, errors.New("give settings to set, remove to take away, or secret_files")
		}

		given := maps.Clone(in.Settings)
		if given == nil {
			given = map[string]string{}
		}
		sameList(have, given, "content", "nodes")
		send, err := out.changesTo(have, given, in.Remove)
		if err != nil {
			return nil, out, err
		}
		if err := out.secretsIn(send, in.SecretFiles); err != nil {
			return nil, out, err
		}
		if len(send) == 0 {
			out.noted("nothing needed doing: %s is already as asked", in.Storage)
		}
		if len(send) == 0 || in.DryRun {
			s, ferr := findStorage(ctx, r, in.Storage)
			out.Storage = &s

			return nil, out, ferr
		}

		withDigest(send, have)
		if err := settingsCall(ctx, r.pve, http.MethodPut, "/storage/"+url.PathEscape(in.Storage), send, nil); err != nil {
			return nil, out, fmt.Errorf("changing the storage %s: %w", in.Storage, err)
		}
		s, err := findStorage(ctx, r, in.Storage)
		out.Storage = &s

		return nil, out, err
	})

	type storageScanIn struct {
		Node         string `json:"node"                    jsonschema:"the node to look from, as node_list names it"`
		Kind         string `json:"kind"                    jsonschema:"what to look for: nfs for a server's exports, cifs for its shares, pbs for a backup server's datastores, iscsi for a portal's targets, lvm for the node's volume groups, lvmthin for a volume group's thin pools, zfs for the node's pools"`
		Server       string `json:"server,omitempty"        jsonschema:"for nfs, cifs and pbs, the server's address"`
		Portal       string `json:"portal,omitempty"        jsonschema:"for iscsi, the portal's address"`
		VolumeGroup  string `json:"volume_group,omitempty"  jsonschema:"for lvmthin, the volume group"`
		Username     string `json:"username,omitempty"      jsonschema:"for cifs and pbs, who to sign in as; for pbs a user, user@realm, or a token, user@realm!name"`
		Domain       string `json:"domain,omitempty"        jsonschema:"for cifs, the Windows domain"`
		PasswordFile string `json:"password_file,omitempty" jsonschema:"for cifs and pbs, the full path of a file holding the password or token secret, read and never answered"`
		Fingerprint  string `json:"fingerprint,omitempty"   jsonschema:"for pbs, the server's certificate fingerprint, when it is not trusted otherwise"`
		Port         int    `json:"port,omitempty"          jsonschema:"for pbs, its port when not 8007"`
	}
	type storageScanOut struct {
		Node  string              `json:"node"`
		Kind  string              `json:"kind"`
		Found []map[string]string `json:"found" jsonschema:"what there is, by PVE's names: path for an export, share, store for a datastore, target, vg, lv or pool, as storage_add's settings take them"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "storage_scan",
		Description: "Find what there is to add as a storage, as a node sees it: an NFS server's exports, an SMB server's shares, a Proxmox Backup Server's datastores, an iSCSI portal's targets, or the node's own LVM volume groups, thin pools and ZFS pools.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in storageScanIn) (*mcp.CallToolResult, storageScanOut, error) {
		out := storageScanOut{Node: in.Node, Kind: in.Kind, Found: []map[string]string{}}
		query := url.Values{}
		switch in.Kind {
		case "nfs", "cifs", "pbs":
			if in.Server == "" {
				return nil, out, fmt.Errorf("server is required for %s: the server's address", in.Kind)
			}
			query.Set("server", in.Server)
		case "iscsi":
			if in.Portal == "" {
				return nil, out, errors.New("portal is required for iscsi: the portal's address")
			}
			query.Set("portal", in.Portal)
		case "lvmthin":
			if in.VolumeGroup == "" {
				return nil, out, errors.New("volume_group is required for lvmthin: storage_scan with kind lvm lists them")
			}
			query.Set("vg", in.VolumeGroup)
		case "lvm", "zfs":
		default:
			return nil, out, fmt.Errorf("kind %q is not nfs, cifs, pbs, iscsi, lvm, lvmthin or zfs", in.Kind)
		}
		if in.Kind == "pbs" && (in.Username == "" || in.PasswordFile == "") {
			return nil, out, errors.New("a Proxmox Backup Server is asked with a username and password_file")
		}
		if in.Kind == "cifs" || in.Kind == "pbs" {
			for k, v := range map[string]string{"username": in.Username, "domain": in.Domain, "fingerprint": in.Fingerprint} {
				if v != "" {
					query.Set(k, v)
				}
			}
			if in.Port != 0 {
				query.Set("port", strconv.Itoa(in.Port))
			}
			if in.PasswordFile != "" {
				password, _, err := passwordFrom(in.PasswordFile)
				if err != nil {
					return nil, out, err
				}
				query.Set("password", password)
			}
		}

		at := nodeAt(in.Node) + "/scan/" + in.Kind
		if len(query) > 0 {
			at += "?" + query.Encode()
		}
		var raw []map[string]json.RawMessage
		if err := readCall(ctx, r.pve, at, &raw); err != nil {
			return nil, out, fmt.Errorf("looking for %s from %s: %w", in.Kind, in.Node, err)
		}
		for _, f := range raw {
			out.Found = append(out.Found, settingsOf(f))
		}

		return nil, out, nil
	})

	type storageDownloadIn struct {
		Storage   string `json:"storage"                      jsonschema:"the storage to download to, which must hold that kind of file"`
		Node      string `json:"node,omitempty"               jsonschema:"the node to download on; one that reaches the storage unless given, which a storage that is not shared needs"`
		URL       string `json:"url,omitempty"                jsonschema:"the address to download from"`
		OCI       string `json:"oci,omitempty"                jsonschema:"instead of url, an OCI image to pull as a container template: docker.io/library/alpine:3.21"`
		Filename  string `json:"filename,omitempty"           jsonschema:"the name to keep it under; the last part of url unless given. Its ending says what it is: .iso or .img an installer image, .tar.zst and the like a container template, anything else a disk image to import"`
		Checksum  string `json:"checksum,omitempty"           jsonschema:"the checksum it must have, checked once downloaded"`
		Algorithm string `json:"checksum_algorithm,omitempty" jsonschema:"md5, sha1, sha224, sha256, sha384 or sha512; sha256 unless given"`
		Insecure  bool   `json:"insecure,omitempty"           jsonschema:"download from a server whose certificate does not check out"`
		Wait      int    `json:"wait,omitempty"               jsonschema:"seconds to wait for it to finish, at most 600; 600 unless given, and 0 is the 600"`
		DryRun    bool   `json:"dry_run,omitempty"            jsonschema:"say what would be downloaded and download nothing"`
	}
	type storageDownloadOut struct {
		changed
		VolID string   `json:"volid,omitempty" jsonschema:"the file's id on the storage, which a guest is made or restored from"`
		Task  *taskRow `json:"task,omitempty"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "storage_download",
		Description: "Download a file to a storage: an installer image, a container template or a disk image to import, from an address, or an OCI image from a registry as a container template. A file of that name already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in storageDownloadIn) (*mcp.CallToolResult, storageDownloadOut, error) {
		out := storageDownloadOut{Changes: []string{}, DryRun: in.DryRun}
		filename := in.Filename
		switch {
		case (in.URL == "") == (in.OCI == ""):
			return nil, out, errors.New("give url or oci, one of them")
		case in.URL != "" && filename == "":
			u, err := url.Parse(in.URL)
			if err != nil || u.Host == "" {
				return nil, out, fmt.Errorf("%q is not an address to download from", in.URL)
			}
			filename = path.Base(u.Path)
		}
		if in.Checksum != "" && in.OCI != "" {
			return nil, out, errors.New("an OCI image is checked by its registry: checksum is for url")
		}
		content := "vztmpl"
		if in.URL != "" {
			content = contentOf(filename)
		}

		s, node, err := volumeAt(ctx, r, in.Storage+":", in.Node)
		if err != nil {
			return nil, out, err
		}
		if !slices.Contains(s.Content, content) {
			return nil, out, fmt.Errorf("%s does not hold %s files, which %s is: storage_update can let it", s.Storage, content, cmp.Or(filename, in.OCI))
		}
		before, err := volumes(ctx, r, node, s.Storage, content)
		if err != nil {
			return nil, out, err
		}
		if filename != "" {
			if volid := s.Storage + ":" + content + "/" + filename; before[volid] != nil {
				out.VolID = volid
				out.noted("nothing needed doing: %s has %s already", s.Storage, filename)

				return nil, out, nil
			}
		}

		at := nodeAt(node) + "/storage/" + url.PathEscape(s.Storage)
		send := map[string]string{}
		if in.OCI != "" {
			at += "/oci-registry-pull"
			send["reference"] = in.OCI
			if filename != "" {
				send["filename"] = filename
			}
			out.did("would pull %s to %s on %s", "pulled %s to %s on %s", in.OCI, s.Storage, node)
		} else {
			at += "/download-url"
			send["url"], send["filename"], send["content"] = in.URL, filename, content
			send["verify-certificates"] = map[bool]string{true: "0", false: "1"}[in.Insecure]
			if in.Checksum != "" {
				send["checksum"], send["checksum-algorithm"] = in.Checksum, cmp.Or(in.Algorithm, "sha256")
			}
			out.did("would download %s to %s on %s as %s", "downloaded %s to %s on %s as %s", in.URL, s.Storage, node, filename)
		}
		if in.DryRun {
			return nil, out, nil
		}

		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPost, at, send, &upid); err != nil {
			return nil, out, fmt.Errorf("downloading to %s: %w", s.Storage, err)
		}
		if out.Task, err = followTask(ctx, r, &upid, "downloading "+cmp.Or(filename, in.OCI), cmp.Or(in.Wait, 600), 10*time.Minute); err != nil {
			return nil, out, err
		}
		out.stillRunning(out.Task)
		if out.Task != nil && out.Task.Status == "running" {
			return nil, out, nil
		}
		after, err := volumes(ctx, r, node, s.Storage, content)
		for volid := range after {
			if before[volid] == nil && (filename == "" || strings.HasSuffix(volid, "/"+filename)) {
				out.VolID = volid
			}
		}

		return nil, out, err
	})

	type volumeIn struct {
		VolID string `json:"volid"          jsonschema:"the volume's id, storage:path, as storage_content gives it"`
		Node  string `json:"node,omitempty" jsonschema:"the node it is on, for a storage that is not shared; one that reaches the storage unless given"`
	}
	type storageVolumeUpdateIn struct {
		volumeIn
		Notes     *string `json:"notes,omitempty"     jsonschema:"the notes to keep with a backup; an empty one takes them away"`
		Protected *bool   `json:"protected,omitempty" jsonschema:"keep a backup from being pruned or removed, or let it be"`
		DryRun    bool    `json:"dry_run,omitempty"   jsonschema:"say what would change and change nothing"`
	}
	type storageVolumeOut struct {
		changed
		Volume map[string]string `json:"volume,omitempty" jsonschema:"the volume once changed, by PVE's names"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "storage_volume_update",
		Description: "Change a backup's notes, or keep it from being pruned or removed, protected, or let it be.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in storageVolumeUpdateIn) (*mcp.CallToolResult, storageVolumeOut, error) {
		out := storageVolumeOut{Changes: []string{}, DryRun: in.DryRun}
		if in.Notes == nil && in.Protected == nil {
			return nil, out, errors.New("give notes or protected")
		}
		s, node, err := volumeAt(ctx, r, in.VolID, in.Node)
		if err != nil {
			return nil, out, err
		}
		all, err := volumes(ctx, r, node, s.Storage, "")
		if err != nil {
			return nil, out, err
		}
		have := all[in.VolID]
		if have == nil {
			return nil, out, fmt.Errorf("%s on %s has no %s: storage_content lists what it holds", s.Storage, node, in.VolID)
		}

		send := map[string]string{}
		if in.Notes != nil && strings.TrimSpace(*in.Notes) != strings.TrimSpace(have["notes"]) {
			send["notes"] = *in.Notes
			out.did("would set its notes to %q", "set its notes to %q", *in.Notes)
		}
		if in.Protected != nil && *in.Protected != (have["protected"] == "1") {
			send["protected"] = map[bool]string{true: "1", false: "0"}[*in.Protected]
			out.did("would %s it", "%sed it", map[bool]string{true: "protect", false: "unprotect"}[*in.Protected])
		}
		out.Volume = have
		switch {
		case len(send) == 0:
			out.noted("nothing needed doing: %s is already as asked", in.VolID)

			return nil, out, nil
		case in.DryRun:
			return nil, out, nil
		}

		if err := settingsCall(ctx, r.pve, http.MethodPut, nodeAt(node)+"/storage/"+url.PathEscape(s.Storage)+"/content/"+url.PathEscape(in.VolID), send, nil); err != nil {
			return nil, out, fmt.Errorf("changing %s: %w", in.VolID, err)
		}
		all, err = volumes(ctx, r, node, s.Storage, "")
		out.Volume = all[in.VolID]

		return nil, out, err
	})

	type storageVolumeDeleteIn struct {
		volumeIn
		Wait    int  `json:"wait,omitempty"    jsonschema:"seconds to wait for it to go, at most 600; 60 unless given, and 0 is the 60"`
		Confirm bool `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type storageVolumeDeleteOut struct {
		removal
		Task *taskRow `json:"task,omitempty"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "storage_volume_delete",
		Description: "Remove a file from a storage for good: a backup, an installer image, a container template, or a disk no guest uses any more. A protected backup, and a disk a guest still has, are refused. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in storageVolumeDeleteIn) (*mcp.CallToolResult, storageVolumeDeleteOut, error) {
		var out storageVolumeDeleteOut
		s, node, err := volumeAt(ctx, r, in.VolID, in.Node)
		if err != nil {
			return nil, out, err
		}
		all, err := volumes(ctx, r, node, s.Storage, "")
		if err != nil {
			return nil, out, err
		}
		v := all[in.VolID]
		switch {
		case v == nil:
			return nil, out, fmt.Errorf("%s on %s has no %s: storage_content lists what it holds", s.Storage, node, in.VolID)
		case v["protected"] == "1":
			return nil, out, fmt.Errorf("%s is protected: storage_volume_update with protected false lets it go", in.VolID)
		}
		if err := notADiskInUse(ctx, r, v); err != nil {
			return nil, out, err
		}

		size, _ := strconv.ParseInt(v["size"], 10, 64)
		out.goes("%s, %s of %s, from %s", in.VolID, v["content"], bytesOf(size), s.Storage)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		var upid string
		if err := deleteInto(ctx, r.pve, nodeAt(node)+"/storage/"+url.PathEscape(s.Storage)+"/content/"+url.PathEscape(in.VolID), nil, &upid); err != nil {
			return nil, out, fmt.Errorf("removing %s: %w", in.VolID, err)
		}
		if upid != "" {
			if out.Task, err = followTask(ctx, r, &upid, "removing "+in.VolID, in.Wait, time.Minute); err != nil {
				return nil, out, err
			}
		}
		out.done()

		return nil, out, nil
	})

	type pruneRow struct {
		VolID string `json:"volid"`
		VMID  int64  `json:"vmid,omitempty"`
		When  string `json:"taken,omitempty"`
		Mark  string `json:"mark"            jsonschema:"keep, remove, protected, or renamed for a file PVE does not know the name of"`
	}
	type backupPruneIn struct {
		Storage string `json:"storage"           jsonschema:"the storage the backups are on"`
		Node    string `json:"node,omitempty"    jsonschema:"the node to prune on, for a storage that is not shared; one that reaches the storage unless given"`
		Guest   string `json:"guest,omitempty"   jsonschema:"only this guest's backups, by id (100) or name"`
		Keep    string `json:"keep,omitempty"    jsonschema:"which to keep, as PVE writes it: keep-last=3,keep-daily=7,keep-weekly=4; the storage's own keep settings unless given"`
		Wait    int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to finish, at most 600; 120 unless given, and 0 is the 120"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"prune them: without this the answer says what would go and removes nothing"`
	}
	type backupPruneOut struct {
		removal
		Backups []pruneRow `json:"backups"        jsonschema:"each backup and what pruning does with it, newest first"`
		Task    *taskRow   `json:"task,omitempty"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "backup_prune",
		Description: "Remove the backups on a storage that its keep settings, or those given, do not keep, for every guest or one. Protected backups are kept. Without confirm the answer says which would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in backupPruneIn) (*mcp.CallToolResult, backupPruneOut, error) {
		out := backupPruneOut{Backups: []pruneRow{}}
		if in.Keep != "" && !keepForm.MatchString(in.Keep) {
			return nil, out, fmt.Errorf("%q is not which backups to keep as PVE writes it: keep-last=3,keep-daily=7", in.Keep)
		}
		s, node, err := volumeAt(ctx, r, in.Storage+":", in.Node)
		if err != nil {
			return nil, out, err
		}
		query := url.Values{}
		if in.Keep != "" {
			query.Set("prune-backups", in.Keep)
		}
		if in.Guest != "" {
			g, gerr := findGuest(ctx, r, in.Guest)
			if gerr != nil {
				return nil, out, gerr
			}
			query.Set("vmid", strconv.FormatInt(g.VMID, 10))
			query.Set("type", g.Type)
		}

		at := nodeAt(node) + "/storage/" + url.PathEscape(s.Storage) + "/prunebackups"
		var raw []map[string]json.RawMessage
		read := at
		if len(query) > 0 {
			read += "?" + query.Encode()
		}
		if err := readCall(ctx, r.pve, read, &raw); err != nil {
			return nil, out, fmt.Errorf("working out what pruning %s removes: %w", s.Storage, err)
		}
		for _, b := range raw {
			v := settingsOf(b)
			vmid, _ := strconv.ParseInt(v["vmid"], 10, 64)
			taken, _ := strconv.ParseInt(v["ctime"], 10, 64)
			out.Backups = append(out.Backups, pruneRow{VolID: v["volid"], VMID: vmid, When: when(taken), Mark: v["mark"]})
		}
		slices.SortFunc(out.Backups, func(a, b pruneRow) int { return cmp.Or(cmp.Compare(b.When, a.When), cmp.Compare(a.VolID, b.VolID)) })
		for _, b := range out.Backups {
			if b.Mark == "remove" {
				out.goes("%s, taken %s", b.VolID, b.When)
			}
		}
		if len(out.WouldGo) == 0 {
			out.Note = "nothing would go: every backup is kept"

			return nil, out, nil
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm prunes them"

			return nil, out, nil
		}

		var upid string
		if err := deleteInto(ctx, r.pve, at, query, &upid); err != nil {
			return nil, out, fmt.Errorf("pruning %s: %w", s.Storage, err)
		}
		if out.Task, err = followTask(ctx, r, &upid, "pruning "+s.Storage, cmp.Or(in.Wait, 120), 2*time.Minute); err != nil {
			return nil, out, err
		}
		out.done()

		return nil, out, nil
	})

	type backupConfigIn struct {
		VolID string `json:"volid"          jsonschema:"the backup's id, storage:backup/..., as guest_backups gives it"`
		Node  string `json:"node,omitempty" jsonschema:"the node it is on, for a storage that is not shared; one that reaches the storage unless given"`
	}
	type backupConfigOut struct {
		VolID  string   `json:"volid"`
		Config []string `json:"config" jsonschema:"the guest's configuration as it was backed up, line by line, as PVE writes it"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "backup_config",
		Description: "Read the configuration a backup holds of its guest, as it was when backed up: its disks, memory, network and the rest, to see what restoring it brings back.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in backupConfigIn) (*mcp.CallToolResult, backupConfigOut, error) {
		out := backupConfigOut{VolID: in.VolID, Config: []string{}}
		_, node, err := volumeAt(ctx, r, in.VolID, in.Node)
		if err != nil {
			return nil, out, err
		}
		var text string
		if err := readCall(ctx, r.pve, nodeAt(node)+"/vzdump/extractconfig?volume="+url.QueryEscape(in.VolID), &text); err != nil {
			return nil, out, fmt.Errorf("reading what %s holds: %w", in.VolID, err)
		}
		for line := range strings.SplitSeq(strings.TrimRight(text, "\n"), "\n") {
			out.Config = append(out.Config, line)
		}

		return nil, out, nil
	})
}

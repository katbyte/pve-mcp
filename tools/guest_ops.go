package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A guest restored from a backup, its disks grown and moved, what its agent says of it, and many guests started, shut down, suspended or moved
// at once.

// sizeForm is a disk's size as PVE writes it: 8G, 512M, or a number of bytes.
var sizeForm = regexp.MustCompile(`^(\d+(?:\.\d+)?)([KMGT]?)$`)

// sizeBytes is a disk size, as PVE writes it, in bytes.
func sizeBytes(size string) (int64, bool) {
	m := sizeForm.FindStringSubmatch(strings.ToUpper(strings.TrimSpace(size)))
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}

	return int64(n * float64(int64(1)<<(10*strings.Index(" KMGT", cmp.Or(m[2], " "))))), true
}

// diskOf is a guest's disk by its setting, with the storage it is on and its size, or an error saying why it is not one that can be changed.
func diskOf(config map[string]string, g guestRef, disk string) (storage string, size int64, err error) {
	value, ok := config[disk]
	switch {
	case !ok:
		disks := []string{}
		for _, k := range slices.Sorted(maps.Keys(config)) {
			if diskSetting.MatchString(k) && !strings.Contains(config[k], "media=cdrom") {
				disks = append(disks, k)
			}
		}

		return "", 0, fmt.Errorf("%s has no disk %s: it has %s", g.named(), disk, cmp.Or(strings.Join(disks, ", "), "none"))
	case !diskSetting.MatchString(disk) || strings.Contains(value, "media=cdrom"):
		return "", 0, fmt.Errorf("%s of %s is not a disk", disk, g.named())
	}
	volid, opts, _ := strings.Cut(value, ",")
	storage, _, _ = strings.Cut(volid, ":")
	for opt := range strings.SplitSeq(opts, ",") {
		if v, ok := strings.CutPrefix(opt, "size="); ok {
			size, _ = sizeBytes(v)
		}
	}

	return storage, size, nil
}

// agentDown is whether PVE refused a call to a guest's agent because none is running in it, or none is set up.
func agentDown(err error) bool {
	msg := strings.ToLower(fmt.Sprint(err))

	return strings.Contains(msg, "agent is not running") || strings.Contains(msg, "no qemu guest agent configured") || strings.Contains(msg, "not running")
}

// agentReads are the agent's commands that only read.
var agentReads = []string{"info", "ping", "get-osinfo", "get-host-name", "network-get-interfaces", "get-fsinfo", "get-users", "get-time", "get-timezone", "get-vcpus", "get-memory-blocks", "get-memory-block-info", "get-load", "get-cpustats", "get-disks", "get-diskstats", "fsfreeze-status"}

// bulkActions are what is done to many guests at once, and the status a guest already done is in.
var bulkActions = map[string]string{"start": "running", "shutdown": "stopped", "suspend": "", "migrate": ""}

func registerGuestOpsTools(r *registry) {
	type guestRestoreIn struct {
		Backup  string `json:"backup"            jsonschema:"the backup to restore, by its id, storage:backup/..., as guest_backups gives it"`
		VMID    int64  `json:"vmid,omitempty"    jsonschema:"the id of the guest it becomes; the next free one unless given"`
		Name    string `json:"name,omitempty"    jsonschema:"the name it gets, a container's host name too; the backup's unless given"`
		Replace bool   `json:"replace,omitempty" jsonschema:"restore over the guest with that id, which must be stopped: its disks are replaced by the backup's"`
		Node    string `json:"node,omitempty"    jsonschema:"the node to restore it on; a guest's own when it is replaced, the backup's own when its storage is not shared, and the only node there is otherwise, unless given"`
		Storage string `json:"storage,omitempty" jsonschema:"the storage its disks go on; where they were when backed up unless given"`
		Unique  bool   `json:"unique,omitempty"  jsonschema:"give its network cards new addresses, so it can run beside the guest it was backed up from"`
		Start   bool   `json:"start,omitempty"   jsonschema:"start it once restored"`
		Pool    string `json:"pool,omitempty"    jsonschema:"the resource pool to put it in"`
		Wait    int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to be restored, at most 600; 600 unless given, and 0 is the 600"`
		DryRun  bool   `json:"dry_run,omitempty" jsonschema:"say what would be restored and restore nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_restore",
		Description: "Restore a guest from a backup, as a new guest, or over the guest with that id with replace, whose disks it then replaces. backup_config shows what the backup holds first.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestRestoreIn) (*mcp.CallToolResult, madeOut, error) {
		out := madeOut{Changes: []string{}, DryRun: in.DryRun}
		s, node, err := volumeAt(ctx, r, in.Backup, "")
		if err != nil {
			return nil, out, err
		}
		all, err := volumes(ctx, r, node, s.Storage, "backup")
		if err != nil {
			return nil, out, err
		}
		b := all[in.Backup]
		if b == nil {
			return nil, out, fmt.Errorf("%s holds no backup %s: guest_backups lists them", s.Storage, in.Backup)
		}
		kind := b["subtype"]
		if kind == "" {
			kind = map[bool]string{true: typeContainer, false: typeVM}[strings.Contains(b["format"], "ct") || strings.HasPrefix(b["format"], "tar")]
		}

		vmid := in.VMID
		at := in.Node
		if vmid > 0 {
			have, ok, lerr := guestByID(ctx, r, vmid)
			switch {
			case lerr != nil:
				return nil, out, lerr
			case ok && !in.Replace:
				return nil, out, fmt.Errorf("the id %d is taken by the %s %s: give another, none for the next free one, or replace to restore over it", vmid, kindName(have.Type), cmp.Or(have.Name, "with no name"))
			case ok && have.Type != kind:
				return nil, out, fmt.Errorf("%d is a %s and the backup is of a %s: give another id", vmid, kindName(have.Type), kindName(kind))
			case ok:
				// asked of its node, as the cluster's list is a few seconds behind a guest that has just stopped
				now, serr := guestState(ctx, r, guestRef{VMID: have.VMID, Name: have.Name, Type: have.Type, Node: have.Node})
				switch {
				case serr != nil:
					return nil, out, serr
				case now != "stopped":
					return nil, out, fmt.Errorf("%d (%s) is %s: stop it before restoring over it", vmid, have.Name, now)
				}
				at = cmp.Or(at, have.Node)
				out.did("would replace the disks of %d (%s) with the backup's", "replaced the disks of %d (%s) with the backup's", vmid, have.Name)
			}
		} else if vmid, err = nextID(ctx, r); err != nil {
			return nil, out, err
		}
		// a backup on storage each node has its own of is restored on the node it is on
		if at == "" && !s.Shared {
			at = node
		}
		if at, err = nodeFor(ctx, r, at); err != nil {
			return nil, out, err
		}

		made := guestRef{VMID: vmid, Type: kind, Node: at}
		send := map[string]string{"vmid": strconv.FormatInt(vmid, 10)}
		if kind == typeContainer {
			send["ostemplate"], send["restore"] = in.Backup, "1"
		} else {
			send["archive"] = in.Backup
		}
		named := map[bool]string{true: "hostname", false: "name"}[kind == typeContainer]
		for k, v := range map[string]string{"storage": in.Storage, "pool": in.Pool, named: in.Name} {
			if v != "" {
				send[k] = v
			}
		}
		for k, v := range map[string]bool{"force": in.Replace, "unique": in.Unique, "start": in.Start} {
			if v {
				send[k] = "1"
			}
		}
		out.did("would restore %s as the %s %d on %s", "restored %s as the %s %d on %s", in.Backup, kindName(kind), vmid, at)
		if in.DryRun {
			return nil, out, nil
		}

		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPost, nodeAt(at)+"/"+kind, send, &upid); err != nil {
			return nil, out, fmt.Errorf("restoring %s: %w", in.Backup, err)
		}
		if out.Task, err = followTask(ctx, r, &upid, "restoring "+in.Backup, cmp.Or(in.Wait, 600), 10*time.Minute); err != nil {
			return nil, out, err
		}
		out.stillRunning(out.Task)
		if in.Name != "" {
			out.Guest, err = shown(ctx, r, &out.changed, made.VMID, in.Name)
		} else {
			out.Guest, err = listedAs(ctx, r, made.VMID, func(g guestRow, ok bool) bool { return ok && g.Status != "unknown" })
		}

		return nil, out, err
	})

	type guestDiskOut struct {
		changed
		Disk string   `json:"disk,omitempty" jsonschema:"the disk's setting once changed, as the guest's configuration has it"`
		Task *taskRow `json:"task,omitempty"`
	}

	type guestDiskResizeIn struct {
		Guest  string `json:"guest"             jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		Disk   string `json:"disk"              jsonschema:"the disk, by its setting: scsi0, virtio1, rootfs, mp0"`
		Size   string `json:"size"              jsonschema:"the size it should be: 20G, 512M; PVE only grows a disk"`
		Wait   int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to finish, at most 600; 120 unless given, and 0 is the 120"`
		DryRun bool   `json:"dry_run,omitempty" jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_disk_resize",
		Description: "Grow a guest's disk to the size given, running or not; the system inside then grows its partition and file system itself. A disk is never shrunk, and one that size or bigger already is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestDiskResizeIn) (*mcp.CallToolResult, guestDiskOut, error) {
		out := guestDiskOut{Changes: []string{}, DryRun: in.DryRun}
		want, ok := sizeBytes(in.Size)
		if !ok || want == 0 {
			return nil, out, fmt.Errorf("%q is not a size as PVE writes it: 20G, 512M", in.Size)
		}
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		config, err := guestConfig(ctx, r.pve, g)
		if err != nil {
			return nil, out, err
		}
		_, have, err := diskOf(config, g, in.Disk)
		if err != nil {
			return nil, out, err
		}
		out.Disk = config[in.Disk]
		switch {
		case have == want:
			out.noted("nothing needed doing: %s of %s is %s already", in.Disk, g.named(), bytesOf(have))

			return nil, out, nil
		case have > want:
			return nil, out, fmt.Errorf("%s of %s is %s, bigger than %s, and PVE never shrinks a disk", in.Disk, g.named(), bytesOf(have), bytesOf(want))
		}

		out.did("would grow %s of %s from %s to %s", "grew %s of %s from %s to %s", in.Disk, g.named(), bytesOf(have), bytesOf(want))
		if in.DryRun {
			return nil, out, nil
		}
		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPut, guestPath(g)+"/resize", map[string]string{"disk": in.Disk, "size": strings.ToUpper(strings.TrimSpace(in.Size)), "digest": config["digest"]}, &upid); err != nil {
			return nil, out, fmt.Errorf("growing %s of %s: %w", in.Disk, g.named(), err)
		}
		if upid != "" {
			if out.Task, err = followTask(ctx, r, &upid, "growing "+in.Disk, cmp.Or(in.Wait, 120), 2*time.Minute); err != nil {
				return nil, out, err
			}
		}
		if config, err = guestConfig(ctx, r.pve, g); err == nil {
			out.Disk = config[in.Disk]
		}

		return nil, out, err
	})

	type guestDiskMoveIn struct {
		Guest        string `json:"guest"                   jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		Disk         string `json:"disk"                    jsonschema:"the disk, by its setting: scsi0, virtio1, rootfs, mp0, unused0"`
		Storage      string `json:"storage,omitempty"       jsonschema:"the storage to move it to"`
		ToGuest      string `json:"to_guest,omitempty"      jsonschema:"instead, or as well, give the disk to this guest, on the same node"`
		ToDisk       string `json:"to_disk,omitempty"       jsonschema:"with to_guest, the setting it takes there: scsi1, mp1; the same as it has unless given"`
		Format       string `json:"format,omitempty"        jsonschema:"for a virtual machine's disk, the format to keep it in on the new storage: raw, qcow2 or vmdk"`
		DeleteSource bool   `json:"delete_source,omitempty" jsonschema:"remove the old copy once moved; it is kept as an unused disk unless given"`
		Wait         int    `json:"wait,omitempty"          jsonschema:"seconds to wait for it to finish, at most 600; 600 unless given, and 0 is the 600"`
		DryRun       bool   `json:"dry_run,omitempty"       jsonschema:"say what would be moved and move nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_disk_move",
		Description: "Move a guest's disk to another storage, a virtual machine's while it runs and a container's while it is stopped, or give it to another guest on the same node. The old copy is kept as an unused disk unless delete_source is given. A disk on that storage already is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestDiskMoveIn) (*mcp.CallToolResult, guestDiskOut, error) {
		out := guestDiskOut{Changes: []string{}, DryRun: in.DryRun}
		if in.Storage == "" && in.ToGuest == "" {
			return nil, out, errors.New("give storage to move it to, or to_guest to give it to")
		}
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		config, err := guestConfig(ctx, r.pve, g)
		if err != nil {
			return nil, out, err
		}
		on, _, err := diskOf(config, g, in.Disk)
		if err != nil {
			return nil, out, err
		}
		out.Disk = config[in.Disk]
		if in.ToGuest == "" && on == in.Storage {
			out.noted("nothing needed doing: %s of %s is on %s already", in.Disk, g.named(), on)

			return nil, out, nil
		}

		var send map[string]string
		if g.Type == typeContainer {
			send = map[string]string{"volume": in.Disk}
		} else {
			send = map[string]string{"disk": in.Disk}
			if in.Format != "" {
				send["format"] = in.Format
			}
		}
		send["digest"] = config["digest"]
		if in.DeleteSource {
			send["delete"] = "1"
		}
		if in.Storage != "" {
			send["storage"] = in.Storage
			out.did("would move %s of %s from %s to %s", "moved %s of %s from %s to %s", in.Disk, g.named(), on, in.Storage)
		}
		if in.ToGuest != "" {
			to, terr := findGuest(ctx, r, in.ToGuest)
			switch {
			case terr != nil:
				return nil, out, terr
			case to.Node != g.Node || to.Type != g.Type:
				return nil, out, fmt.Errorf("%s can take %s's disk only as a %s on %s", to.named(), g.named(), kindName(g.Type), g.Node)
			}
			send["target-vmid"] = strconv.FormatInt(to.VMID, 10)
			key := map[bool]string{true: "target-volume", false: "target-disk"}[g.Type == typeContainer]
			send[key] = cmp.Or(in.ToDisk, in.Disk)
			out.did("would give %s of %s to %s as %s", "gave %s of %s to %s as %s", in.Disk, g.named(), to.named(), send[key])
		}
		if in.DryRun {
			return nil, out, nil
		}

		call := map[bool]string{true: "/move_volume", false: "/move_disk"}[g.Type == typeContainer]
		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPost, guestPath(g)+call, send, &upid); err != nil {
			return nil, out, fmt.Errorf("moving %s of %s: %w", in.Disk, g.named(), err)
		}
		if out.Task, err = followTask(ctx, r, &upid, "moving "+in.Disk, cmp.Or(in.Wait, 600), 10*time.Minute); err != nil {
			return nil, out, err
		}
		out.stillRunning(out.Task)
		if in.ToGuest == "" {
			if config, err = guestConfig(ctx, r.pve, g); err == nil {
				out.Disk = config[in.Disk]
			}
		}

		return nil, out, err
	})

	type addressRow struct {
		Interface string   `json:"interface"`
		MAC       string   `json:"mac,omitempty"`
		Addresses []string `json:"addresses"     jsonschema:"its addresses, each with its network: 192.0.2.21/24"`
	}
	type guestAgentIn struct {
		Guest   string `json:"guest"             jsonschema:"the virtual machine, by id (100) or by name where no other guest has it"`
		Command string `json:"command,omitempty" jsonschema:"one thing to ask its agent, which answers in its own words: get-osinfo, get-fsinfo, get-users, get-time, info and the like. Unless given, its system, host name and addresses"`
	}
	type guestAgentOut struct {
		Guest     string       `json:"guest"`
		Running   bool         `json:"running"             jsonschema:"whether its agent answers"`
		System    string       `json:"system,omitempty"    jsonschema:"the system it runs, as the agent names it"`
		HostName  string       `json:"host_name,omitempty"`
		Addresses []addressRow `json:"addresses,omitempty" jsonschema:"its network cards' addresses, as the system inside has them"`
		Result    any          `json:"result,omitempty"    jsonschema:"the agent's answer to the command given, as it gives it"`
		Note      string       `json:"note,omitempty"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "guest_agent",
		Description: "Ask a virtual machine's guest agent about the system inside it: unless a command is given, its system, host name and every network card's addresses, which PVE cannot see otherwise. A machine with no agent running answers that, not an error.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestAgentIn) (*mcp.CallToolResult, guestAgentOut, error) {
		g, err := findGuest(ctx, r, in.Guest)
		out := guestAgentOut{Guest: in.Guest}
		switch {
		case err != nil:
			return nil, out, err
		case g.Type == typeContainer:
			return nil, out, fmt.Errorf("%s is a container, which has no guest agent: guest_get shows its addresses", g.named())
		case in.Command != "" && !slices.Contains(agentReads, in.Command):
			return nil, out, fmt.Errorf("%q is not something the agent is asked here: %s", in.Command, strings.Join(agentReads, ", "))
		}
		out.Guest = g.named()

		ask := func(command string, into any) (bool, error) {
			var answer struct {
				Result json.RawMessage `json:"result"`
			}
			if err := settingsCall(ctx, r.pve, http.MethodPost, guestPath(g)+"/agent", map[string]string{"command": command}, &answer); err != nil {
				if agentDown(err) {
					out.Note = fmt.Sprintf("the guest agent of %s does not answer: it is not running, the machine is off, or the agent is not set up (agent: 1)", g.named())

					return false, nil
				}

				return false, fmt.Errorf("asking the agent of %s: %w", g.named(), err)
			}
			out.Running = true

			if len(answer.Result) == 0 {
				return true, nil
			}

			return true, json.Unmarshal(answer.Result, into)
		}

		if in.Command != "" {
			_, err := ask(in.Command, &out.Result)

			return nil, out, err
		}
		var osinfo struct {
			Pretty string `json:"pretty-name"`
			Name   string `json:"name"`
		}
		if ok, err := ask("get-osinfo", &osinfo); !ok || err != nil {
			return nil, out, err
		}
		out.System = cmp.Or(osinfo.Pretty, osinfo.Name)
		var host struct {
			Name string `json:"host-name"`
		}
		if _, err := ask("get-host-name", &host); err != nil {
			return nil, out, err
		}
		out.HostName = host.Name
		var cards []struct {
			Name    string `json:"name"`
			MAC     string `json:"hardware-address"`
			Address []struct {
				IP     string `json:"ip-address"`
				Prefix int    `json:"prefix"`
			} `json:"ip-addresses"`
		}
		if _, err := ask("network-get-interfaces", &cards); err != nil {
			return nil, out, err
		}
		for _, c := range cards {
			if c.Name == "lo" {
				continue
			}
			row := addressRow{Interface: c.Name, MAC: c.MAC, Addresses: []string{}}
			for _, a := range c.Address {
				row.Addresses = append(row.Addresses, a.IP+"/"+strconv.Itoa(a.Prefix))
			}
			out.Addresses = append(out.Addresses, row)
		}

		return nil, out, nil
	})

	type guestsBulkIn struct {
		Action         string   `json:"action"                     jsonschema:"start, shutdown, suspend or migrate"`
		Guests         []string `json:"guests"                     jsonschema:"the guests, by id (100) or by name"`
		Target         string   `json:"target,omitempty"           jsonschema:"for migrate, the node to move them to"`
		Online         bool     `json:"online,omitempty"           jsonschema:"for migrate, move running virtual machines while they run"`
		WithLocalDisks bool     `json:"with_local_disks,omitempty" jsonschema:"for migrate, copy disks on a node's own storage too"`
		ForceStop      bool     `json:"force_stop,omitempty"       jsonschema:"for shutdown, stop a guest that has not shut down in time"`
		Timeout        int      `json:"timeout,omitempty"          jsonschema:"for start and shutdown, the seconds to give each guest"`
		Workers        int      `json:"workers,omitempty"          jsonschema:"how many guests to act on at once"`
		Wait           int      `json:"wait,omitempty"             jsonschema:"seconds to wait for it to finish, at most 600; 600 unless given, and 0 is the 600"`
		DryRun         bool     `json:"dry_run,omitempty"          jsonschema:"say what would be done and do nothing"`
	}
	type guestsBulkOut struct {
		changed
		Guests []guestRow `json:"guests"         jsonschema:"the guests as the cluster lists them once done; none on a dry run"`
		Task   *taskRow   `json:"task,omitempty"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_bulk",
		Description: "Start, shut down, suspend or move many guests at once, in one task, a few at a time. A guest already as asked, running for start, stopped for shutdown, on the target for migrate, is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestsBulkIn) (*mcp.CallToolResult, guestsBulkOut, error) {
		out := guestsBulkOut{Changes: []string{}, DryRun: in.DryRun, Guests: []guestRow{}}
		done, known := bulkActions[in.Action]
		switch {
		case !known:
			return nil, out, fmt.Errorf("action %q is not start, shutdown, suspend or migrate", in.Action)
		case len(in.Guests) == 0:
			return nil, out, errors.New("give the guests to act on")
		case in.Action == "migrate" && in.Target == "":
			return nil, out, errors.New("target is required for migrate: the node to move them to")
		}

		vmids := []string{}
		all := []int64{}
		for _, name := range in.Guests {
			g, err := findGuest(ctx, r, name)
			if err != nil {
				return nil, out, err
			}
			row, _, err := guestByID(ctx, r, g.VMID)
			if err != nil {
				return nil, out, err
			}

			// the cluster's list trails a guest just started or stopped by some seconds, so its node is asked whether it runs
			if in.Action != "migrate" {
				now, err := guestState(ctx, r, g)
				if err != nil {
					return nil, out, err
				}
				row.Status = cmp.Or(map[string]string{statePaused: "running", stateHibernated: "stopped"}[now], now)
			}
			switch {
			case slices.Contains(all, g.VMID):
				continue
			case done != "" && row.Status == done, in.Action == "migrate" && row.Node == in.Target, in.Action == "suspend" && row.Status != "running":
				out.noted("%s is %s already", g.named(), map[bool]string{true: "on " + in.Target, false: cmp.Or(done, row.Status)}[in.Action == "migrate"])
			default:
				vmids = append(vmids, strconv.FormatInt(g.VMID, 10))
				out.did("would "+in.Action+" %s", map[string]string{"start": "started", "shutdown": "shut down", "suspend": "suspended", "migrate": "moved"}[in.Action]+" %s", g.named())
			}
			all = append(all, g.VMID)
		}
		if len(vmids) == 0 || in.DryRun {
			return nil, out, nil
		}

		send := map[string]string{"vms": strings.Join(vmids, ",")}
		if in.Workers > 0 {
			send["max-workers"] = strconv.Itoa(in.Workers)
		}
		switch in.Action {
		case "migrate":
			send["target"] = in.Target
			for k, v := range map[string]bool{"online": in.Online, "with-local-disks": in.WithLocalDisks} {
				if v {
					send[k] = "1"
				}
			}
		case "shutdown":
			if in.ForceStop {
				send["force-stop"] = "1"
			}
		}
		if in.Timeout > 0 && (in.Action == "start" || in.Action == "shutdown") {
			send["timeout"] = strconv.Itoa(in.Timeout)
		}

		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/cluster/bulk-action/guest/"+in.Action, send, &upid); err != nil {
			return nil, out, fmt.Errorf("%s of %s: %w", in.Action, strings.Join(vmids, ", "), err)
		}
		var err error
		if out.Task, err = followTask(ctx, r, &upid, in.Action+" of "+strings.Join(vmids, ", "), cmp.Or(in.Wait, 600), 10*time.Minute); err != nil {
			return nil, out, err
		}
		out.stillRunning(out.Task)
		rows, err := guestRows(ctx, r)
		for _, g := range rows {
			if !slices.Contains(all, g.VMID) {
				continue
			}

			// the cluster's list is a few seconds behind a task that just ended, so each guest's state is asked of its node
			if now, serr := guestState(ctx, r, guestRef{VMID: g.VMID, Name: g.Name, Type: g.Type, Node: g.Node}); serr == nil {
				g.Status = now
			} else {
				out.noted("%d (%s) is shown as the cluster lists it, which may be a few seconds behind: %v", g.VMID, g.Name, serr)
			}
			out.Guests = append(out.Guests, g)
		}

		return nil, out, err
	})
}

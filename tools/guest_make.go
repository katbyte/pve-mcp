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

	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Making guests, copying them, changing their settings, making one a template and removing one.

// newDisk is a disk to make, as PVE takes one: the storage it goes on and its size in GiB, local-lvm:8.
var newDisk = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*:\d+(\.\d+)?$`)

// diskSetting is a setting that holds one of a guest's disks.
var diskSetting = regexp.MustCompile(`^(scsi|virtio|sata|ide|mp|unused)[0-9]+$|^(rootfs|efidisk0|tpmstate0)$`)

// kindName is a guest's kind in words.
func kindName(guestType string) string {
	if guestType == typeContainer {
		return "container"
	}

	return "virtual machine"
}

// guestPath is where PVE keeps a guest: /nodes/pve1/qemu/100.
func guestPath(g guestRef) string {
	return fmt.Sprintf("/nodes/%s/%s/%d", g.Node, g.Type, g.VMID)
}

// nodeFor is the node a guest is made on: the one given, which must be in the cluster and up, or the only node there is.
func nodeFor(ctx context.Context, r *registry, given string) (string, error) {
	online, err := onlineNodes(ctx, r)
	if err != nil {
		return "", err
	}
	given = strings.TrimSpace(given)
	switch {
	case given != "" && slices.Contains(online, given):
		return given, nil
	case given != "":
		return "", fmt.Errorf("node %q is not a node of the cluster that is up: the nodes up are %s", given, cmp.Or(strings.Join(online, ", "), "none"))
	case len(online) == 1:
		return online[0], nil
	default:
		return "", fmt.Errorf("node is required: the cluster has %s", strings.Join(online, ", "))
	}
}

// nextID is the lowest guest id the cluster has free. It is read whole, as a node writes the number as text.
func nextID(ctx context.Context, r *registry) (int64, error) {
	var raw json.RawMessage
	if _, err := r.pve.GetClusterNextid(client.AnswerInto(ctx, &raw)); err != nil {
		return 0, fmt.Errorf("asking for a free guest id: %w", err)
	}
	id, err := strconv.ParseInt(text(raw), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("asking for a free guest id: the PVE gave %s", raw)
	}

	return id, nil
}

// guestByID is a guest as the cluster lists it, and whether it is listed.
func guestByID(ctx context.Context, r *registry, vmid int64) (guestRow, bool, error) {
	rows, err := guestRows(ctx, r)
	if err != nil {
		return guestRow{}, false, err
	}
	at := slices.IndexFunc(rows, func(g guestRow) bool { return g.VMID == vmid })
	if at < 0 {
		return guestRow{}, false, nil
	}

	return rows[at], true, nil
}

// listedAs waits up to a minute for the cluster's list of guests to show a guest as wanted, as it trails a change by some seconds, and is the guest
// as last listed.
func listedAs(ctx context.Context, r *registry, vmid int64, wanted func(guestRow, bool) bool) (*guestRow, error) {
	deadline := time.Now().Add(time.Minute)
	for {
		row, ok, err := guestByID(ctx, r, vmid)
		if err != nil {
			return nil, err
		}
		if wanted(row, ok) || time.Now().After(deadline) {
			if !ok {
				return nil, nil
			}

			return &row, nil
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// shown waits for a guest just made to be listed by its name, in a state the node has said, so a call made next finds it by name: the cluster's
// list shows a new guest's name only once the node next reports on its guests.
func shown(ctx context.Context, r *registry, out *changed, vmid int64, name string) (*guestRow, error) {
	row, err := listedAs(ctx, r, vmid, func(g guestRow, ok bool) bool { return ok && g.Name == name && g.Status != "unknown" })
	if err == nil && (row == nil || row.Name != name) {
		out.noted("the cluster's list does not show it as %s yet: give its id, %d, until it does", name, vmid)
	}

	return row, err
}

// madeOut is what a tool that makes a guest answers.
type madeOut struct {
	changed
	Guest *guestRow `json:"guest,omitempty" jsonschema:"the guest as the cluster lists it once made; none on a dry run"`
	Task  *taskRow  `json:"task,omitempty"  jsonschema:"the task that made it, which task_get and task_log follow"`
}

// idFree is whether a new guest may take an id and a name: an id that is taken is refused, unless the guest there is the one asked for, which is
// already made; and with no id given, a name already taken is refused, as a call made twice would make two.
func idFree(ctx context.Context, r *registry, vmid int64, name, guestType string) (already *guestRow, err error) {
	rows, err := guestRows(ctx, r)
	if err != nil {
		return nil, err
	}

	for _, g := range rows {
		switch {
		case vmid > 0 && g.VMID == vmid && g.Type == guestType && strings.EqualFold(g.Name, name):
			return &g, nil
		case vmid > 0 && g.VMID == vmid:
			return nil, fmt.Errorf("the id %d is taken by the %s %s on %s: give another, or none for the next free one", vmid, kindName(g.Type), cmp.Or(g.Name, "with no name"), g.Node)
		case vmid == 0 && name != "" && strings.EqualFold(g.Name, name):
			return nil, fmt.Errorf("a guest is already named %s (%d on %s): give vmid to make another of that name anyway", name, g.VMID, g.Node)
		}
	}

	return nil, nil //nolint:nilnil // no guest is there, and nothing is wrong
}

// settingsSaid is settings as key=value, sorted, with a password kept out.
func settingsSaid(settings map[string]string) string {
	parts := make([]string, 0, len(settings))
	for _, k := range slices.Sorted(maps.Keys(settings)) {
		v := settings[k]
		if slices.Contains(secretSettings, k) {
			v = "(from its file)"
		}
		parts = append(parts, k+"="+v)
	}

	return strings.Join(parts, ", ")
}

// pendingRow is a setting changed while a guest runs that only takes effect when it next starts.
type pendingRow struct {
	Setting string `json:"setting"           jsonschema:"PVE's name for it"`
	Now     string `json:"now,omitempty"     jsonschema:"what it is while the guest runs"`
	After   string `json:"after,omitempty"   jsonschema:"what it becomes when the guest next starts; absent when it is removed then"`
	Removed bool   `json:"removed,omitempty" jsonschema:"it is removed when the guest next starts"`
}

// pendingOf are a guest's settings that wait for it to start again. They are read whole, as the description says each is text, and a node writes
// a number as one.
func pendingOf(ctx context.Context, r *registry, g guestRef) ([]pendingRow, error) {
	var raw []map[string]json.RawMessage
	into := client.AnswerInto(ctx, &raw)

	var err error
	if g.Type == typeContainer {
		_, err = r.pve.GetNodesByNodeLxcByVmidPending(into, g.Node, g.VMID)
	} else {
		_, err = r.pve.GetNodesByNodeQemuByVmidPending(into, g.Node, g.VMID)
	}
	if err != nil {
		return nil, fmt.Errorf("reading the pending settings of guest %d: %w", g.VMID, err)
	}

	rows := []pendingRow{}
	for _, s := range raw {
		_, waits := s["pending"]
		removed := text(s["delete"]) != "" && text(s["delete"]) != "0"
		if !waits && !removed {
			continue
		}
		row := pendingRow{Setting: text(s["key"]), Now: text(s["value"]), Removed: removed}
		if waits && !removed {
			row.After = text(s["pending"])
		}
		rows = append(rows, row)
	}
	sortedBy(rows, func(p pendingRow) string { return p.Setting })

	return rows, nil
}

func registerGuestMaking(r *registry) {
	type guestCreateIn struct {
		Type          string            `json:"type"                      jsonschema:"qemu for a virtual machine, lxc for a container"`
		Name          string            `json:"name"                      jsonschema:"its name, which a container also takes as its host name: letters, digits and dashes"`
		Node          string            `json:"node,omitempty"            jsonschema:"the node to make it on; needed when the cluster has more than one"`
		VMID          int64             `json:"vmid,omitempty"            jsonschema:"its id; the next free one unless given"`
		Template      string            `json:"template,omitempty"        jsonschema:"for a container, the template it is made from, as template_list gives it: local:vztmpl/debian-13-standard_13.1-2_amd64.tar.zst"`
		ISO           string            `json:"iso,omitempty"             jsonschema:"for a virtual machine, an installer held on a storage to boot from: local:iso/debian-13.iso"`
		Memory        int64             `json:"memory_mb,omitempty"       jsonschema:"its memory in MiB; 512 for a container and 512 for a virtual machine unless given"`
		Cores         int64             `json:"cores,omitempty"           jsonschema:"how many processor cores it is given; 1 unless given"`
		Disk          string            `json:"disk,omitempty"            jsonschema:"its disk, as the storage and the size in GiB: local-lvm:8; a container needs one, and a virtual machine has none unless given"`
		Bridge        string            `json:"bridge,omitempty"          jsonschema:"the network bridge its first network card is on, vmbr0; a container gets its address by DHCP. No network card unless given"`
		Pool          string            `json:"pool,omitempty"            jsonschema:"the resource pool to put it in"`
		Tags          []string          `json:"tags,omitempty"            jsonschema:"its tags"`
		Description   string            `json:"description,omitempty"     jsonschema:"notes for it"`
		OnBoot        bool              `json:"on_boot,omitempty"         jsonschema:"start it whenever its node starts"`
		Start         bool              `json:"start,omitempty"           jsonschema:"start it once it is made"`
		Privileged    bool              `json:"privileged,omitempty"      jsonschema:"for a container, run it privileged, as root on the node; it is unprivileged unless this is given"`
		SSHPublicKeys string            `json:"ssh_public_keys,omitempty" jsonschema:"for a container, public keys root may sign in with, one to a line"`
		PasswordFile  string            `json:"password_file,omitempty"   jsonschema:"the full path of a file on the machine this MCP server runs on holding root's password, for a container, or cloud-init's, for a virtual machine; read and never answered"`
		Settings      map[string]string `json:"settings,omitempty"        jsonschema:"any other settings by PVE's own names, as it writes them: {\"scsihw\": \"virtio-scsi-single\", \"net1\": \"virtio,bridge=vmbr1\", \"swap\": \"0\"}"`
		Wait          int               `json:"wait,omitempty"            jsonschema:"seconds to wait for it to be made, at most 600; 120 unless given"`
		DryRun        bool              `json:"dry_run,omitempty"         jsonschema:"say what would be made and make nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_create",
		Description: "Make a guest: a container from a template (template_list, template_download), or a virtual machine, empty or booting an installer. Give the common settings by their own arguments and anything else in settings by PVE's names. A password is read from password_file and never answered. A guest with the id and name asked for already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestCreateIn) (*mcp.CallToolResult, madeOut, error) {
		out := madeOut{Changes: []string{}, DryRun: in.DryRun}
		name := strings.TrimSpace(in.Name)
		switch {
		case in.Type != typeVM && in.Type != typeContainer:
			return nil, out, fmt.Errorf("type %q: want qemu for a virtual machine or lxc for a container", in.Type)
		case name == "":
			return nil, out, errors.New("name is required")
		case in.Type == typeContainer && strings.TrimSpace(in.Template) == "":
			return nil, out, errors.New("template is required for a container: one template_list gives as downloaded, such as local:vztmpl/debian-13-standard_13.1-2_amd64.tar.zst")
		case in.Type == typeContainer && in.Disk == "":
			return nil, out, errors.New("disk is required for a container, as the storage and the size in GiB: local-lvm:8")
		case in.Disk != "" && !newDisk.MatchString(in.Disk):
			return nil, out, fmt.Errorf("disk %q: give the storage and the size in GiB, local-lvm:8", in.Disk)
		case in.Type == typeVM && (in.Template != "" || in.Privileged || in.SSHPublicKeys != ""):
			return nil, out, errors.New("template, privileged and ssh_public_keys are for a container; a virtual machine boots an iso, or is given a disk")
		case in.Type == typeContainer && in.ISO != "":
			return nil, out, errors.New("iso is for a virtual machine; a container is made from a template")
		}

		node, err := nodeFor(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}
		if out.Guest, err = idFree(ctx, r, in.VMID, name, in.Type); err != nil || out.Guest != nil {
			if out.Guest != nil {
				out.noted("nothing needed doing: the %s %d (%s) is already there, on %s", kindName(in.Type), out.Guest.VMID, out.Guest.Name, out.Guest.Node)
			}

			return nil, out, err
		}

		given := map[string]string{}
		if in.Memory > 0 {
			given["memory"] = strconv.FormatInt(in.Memory, 10)
		}
		if in.Cores > 0 {
			given["cores"] = strconv.FormatInt(in.Cores, 10)
		}
		if in.Pool != "" {
			given["pool"] = in.Pool
		}
		if len(in.Tags) > 0 {
			given["tags"] = strings.Join(in.Tags, ";")
		}
		if in.Description != "" {
			given["description"] = in.Description
		}
		if in.OnBoot {
			given["onboot"] = "1"
		}
		if in.Start {
			given["start"] = "1"
		}
		if in.Type == typeContainer {
			given["hostname"], given["ostemplate"], given["rootfs"] = name, strings.TrimSpace(in.Template), in.Disk
			given["unprivileged"] = "1"
			if in.Privileged {
				given["unprivileged"] = "0"
			}
			if in.Bridge != "" {
				given["net0"] = "name=eth0,bridge=" + in.Bridge + ",ip=dhcp"
			}
			if in.SSHPublicKeys != "" {
				given["ssh-public-keys"] = in.SSHPublicKeys
			}
		} else {
			given["name"] = name
			if in.Disk != "" {
				given["scsi0"], given["scsihw"] = in.Disk, "virtio-scsi-single"
			}
			if in.Bridge != "" {
				given["net0"] = "virtio,bridge=" + in.Bridge
			}
			if in.ISO != "" {
				given["ide2"] = strings.TrimSpace(in.ISO) + ",media=cdrom"
			}
		}
		settings, err := merged(in.Settings, given)
		if err != nil {
			return nil, out, err
		}
		if in.PasswordFile != "" {
			password, note, readErr := passwordFrom(in.PasswordFile)
			if readErr != nil {
				return nil, out, readErr
			}
			key := "password"
			if in.Type == typeVM {
				key = "cipassword"
			}
			settings[key] = password
			out.noted("%s", note)
		}

		vmid := in.VMID
		if vmid == 0 {
			if vmid, err = nextID(ctx, r); err != nil {
				return nil, out, err
			}
		}
		g := guestRef{VMID: vmid, Name: name, Type: in.Type, Node: node}
		if in.DryRun {
			out.did("would make the %s %s on %s with %s", "", kindName(in.Type), g.named(), node, settingsSaid(settings))

			return nil, out, nil
		}

		settings["vmid"] = strconv.FormatInt(vmid, 10)
		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/nodes/"+node+"/"+in.Type, settings, &upid); err != nil {
			return nil, out, fmt.Errorf("making the %s %s: %w", kindName(in.Type), g.named(), err)
		}
		out.Task, err = followTask(ctx, r, &upid, "making "+g.named(), in.Wait, 2*time.Minute)
		if err != nil {
			return nil, out, err
		}
		out.did("", "made the %s %s on %s", kindName(in.Type), g.named(), node)
		out.stillRunning(out.Task)
		out.Guest, err = shown(ctx, r, &out.changed, vmid, g.Name)

		return nil, out, err
	})

	type guestCloneIn struct {
		Guest       string `json:"guest"                 jsonschema:"the guest or template to copy, by id (100) or by name where no other guest has it"`
		Name        string `json:"name"                  jsonschema:"the copy's name, which a container also takes as its host name"`
		VMID        int64  `json:"vmid,omitempty"        jsonschema:"the copy's id; the next free one unless given"`
		Node        string `json:"node,omitempty"        jsonschema:"the node to put the copy on; the one the guest is on unless given"`
		Full        *bool  `json:"full,omitempty"        jsonschema:"true copies every disk whole; false makes a linked copy of a template, which shares its disks and takes far less room. A template is copied linked and any other guest whole, unless given"`
		Storage     string `json:"storage,omitempty"     jsonschema:"for a whole copy, the storage its disks go on; the guest's own unless given"`
		Pool        string `json:"pool,omitempty"        jsonschema:"the resource pool to put the copy in"`
		Description string `json:"description,omitempty" jsonschema:"notes for the copy"`
		Snapshot    string `json:"snapshot,omitempty"    jsonschema:"copy the guest as one of its snapshots holds it, rather than as it is now"`
		Wait        int    `json:"wait,omitempty"        jsonschema:"seconds to wait for it to be copied, at most 600; 300 unless given"`
		DryRun      bool   `json:"dry_run,omitempty"     jsonschema:"say what would be copied and copy nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_clone",
		Description: "Copy a guest, most often a template, as a new guest. A template's copy is linked unless full is given: it shares the template's disks and is made in a moment. A copy with the id and name asked for already there is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestCloneIn) (*mcp.CallToolResult, madeOut, error) {
		out := madeOut{Changes: []string{}, DryRun: in.DryRun}
		name := strings.TrimSpace(in.Name)
		if name == "" {
			return nil, out, errors.New("name is required: the copy's name")
		}
		from, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		target := from.Node
		if in.Node != "" {
			if target, err = nodeFor(ctx, r, in.Node); err != nil {
				return nil, out, err
			}
		}
		if out.Guest, err = idFree(ctx, r, in.VMID, name, from.Type); err != nil || out.Guest != nil {
			if out.Guest != nil {
				out.noted("nothing needed doing: the %s %d (%s) is already there, on %s", kindName(from.Type), out.Guest.VMID, out.Guest.Name, out.Guest.Node)
			}

			return nil, out, err
		}

		vmid := in.VMID
		if vmid == 0 {
			if vmid, err = nextID(ctx, r); err != nil {
				return nil, out, err
			}
		}
		how := "a copy"
		if in.Full != nil && *in.Full {
			how = "a whole copy"
		} else if in.Full != nil {
			how = "a linked copy"
		}
		made := guestRef{VMID: vmid, Name: name, Type: from.Type, Node: target}
		if in.DryRun {
			out.did("would make %s %s of %s on %s", "", how, made.named(), from.named(), target)

			return nil, out, nil
		}

		var full *client.Flag
		if in.Full != nil {
			full = new(client.Flag(*in.Full))
		}
		// a copy is made on the guest's own node unless another is named
		onto := ""
		if target != from.Node {
			onto = target
		}
		var upid *string
		if from.Type == typeContainer {
			res, callErr := r.pve.PostNodesByNodeLxcByVmidClone(ctx, from.Node, from.VMID, pve.PostNodesByNodeLxcByVmidCloneRequest{Newid: vmid, Hostname: name, Target: onto, Full: full, Storage: in.Storage, Pool: in.Pool, Description: in.Description, Snapname: in.Snapshot})
			if callErr != nil {
				return nil, out, fmt.Errorf("copying %s: %w", from.named(), callErr)
			}
			upid = res.Answer
		} else {
			res, callErr := r.pve.PostNodesByNodeQemuByVmidClone(ctx, from.Node, from.VMID, pve.PostNodesByNodeQemuByVmidCloneRequest{Newid: vmid, Name: name, Target: onto, Full: full, Storage: in.Storage, Pool: in.Pool, Description: in.Description, Snapname: in.Snapshot})
			if callErr != nil {
				return nil, out, fmt.Errorf("copying %s: %w", from.named(), callErr)
			}
			upid = res.Answer
		}
		if out.Task, err = followTask(ctx, r, upid, "copying "+from.named(), in.Wait, 5*time.Minute); err != nil {
			return nil, out, err
		}
		out.did("", "made %s %s of %s on %s", how, made.named(), from.named(), made.Node)
		out.stillRunning(out.Task)
		out.Guest, err = shown(ctx, r, &out.changed, vmid, made.Name)

		return nil, out, err
	})

	type guestConfigSetIn struct {
		Guest        string            `json:"guest"                   jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		Settings     map[string]string `json:"settings,omitempty"      jsonschema:"the settings to set, by PVE's own names, as it writes them: {\"memory\": \"2048\", \"cores\": \"2\", \"net1\": \"virtio,bridge=vmbr1\", \"scsi1\": \"local-lvm:4\"} adds a 4 GiB disk"`
		Remove       []string          `json:"remove,omitempty"        jsonschema:"settings to take away, by name: [\"net1\"]; a disk taken away is kept as unused0 and so on, which guest_config_set with remove unused0 removes"`
		PasswordFile string            `json:"password_file,omitempty" jsonschema:"for a virtual machine, the full path of a file holding the password cloud-init sets; read and never answered"`
		DryRun       bool              `json:"dry_run,omitempty"       jsonschema:"say what would change and change nothing"`
	}
	type guestConfigSetOut struct {
		changed
		Pending []pendingRow      `json:"pending"          jsonschema:"settings that only take effect when the guest next starts: a restart applies them"`
		Config  map[string]string `json:"config,omitempty" jsonschema:"every setting in its configuration once changed; none on a dry run"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_config_set",
		Description: "Change a guest's settings by PVE's own names, as guest_get gives them: memory, cores, tags, its description, a network card, a disk added by its size. Each change is said with what it was. A running guest takes some only when it next starts, which pending says. Settings already as asked are left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestConfigSetIn) (*mcp.CallToolResult, guestConfigSetOut, error) {
		out := guestConfigSetOut{Changes: []string{}, DryRun: in.DryRun, Pending: []pendingRow{}}
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		settings, err := merged(in.Settings, nil)
		if err != nil {
			return nil, out, err
		}
		if in.PasswordFile != "" {
			if g.Type == typeContainer {
				return nil, out, errors.New("a container's root password is set inside it, not in its settings: password_file is for a virtual machine's cloud-init")
			}
			password, note, readErr := passwordFrom(in.PasswordFile)
			if readErr != nil {
				return nil, out, readErr
			}
			settings["cipassword"] = password
			out.noted("%s", note)
		}
		if len(settings) == 0 && len(in.Remove) == 0 {
			return nil, out, errors.New("give settings to set or remove to take away")
		}

		now, err := guestConfig(ctx, r.pve, g)
		if err != nil {
			return nil, out, err
		}
		// the password is never compared, as PVE does not say it back
		password := settings["cipassword"]
		delete(settings, "cipassword")
		send, err := out.changesTo(now, settings, in.Remove)
		if err != nil {
			return nil, out, err
		}
		if password != "" {
			send["cipassword"] = password
			out.did("would set cloud-init's password of %s", "set cloud-init's password of %s", g.named())
		}
		if len(send) == 0 {
			out.noted("nothing needed doing: %s's settings are already as asked", g.named())

			return nil, out, nil
		}
		if in.DryRun {
			return nil, out, nil
		}

		withDigest(send, now)
		if err := settingsCall(ctx, r.pve, http.MethodPut, guestPath(g)+"/config", send, nil); err != nil {
			return nil, out, fmt.Errorf("changing the settings of %s: %w", g.named(), err)
		}
		if out.Pending, err = pendingOf(ctx, r, g); err != nil {
			return nil, out, err
		}
		if len(out.Pending) > 0 {
			out.noted("%s takes %d of them only when it next starts: guest_reboot applies them", g.named(), len(out.Pending))
		}
		if out.Config, err = guestConfig(ctx, r.pve, g); err != nil {
			return nil, out, err
		}
		delete(out.Config, "digest")
		delete(out.Config, "cipassword")

		return nil, out, nil
	})

	type guestTemplateIn struct {
		Guest  string `json:"guest"             jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		Wait   int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to finish, at most 600; 120 unless given"`
		DryRun bool   `json:"dry_run,omitempty" jsonschema:"say what would be done and do nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_template_convert",
		Description: "Make a stopped guest a template: it is never started again, and guest_clone copies it, linked copies sharing its disks. A template cannot be made a guest again. One that is already a template is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestTemplateIn) (*mcp.CallToolResult, madeOut, error) {
		out := madeOut{Changes: []string{}, DryRun: in.DryRun}
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		row, _, err := guestByID(ctx, r, g.VMID)
		if err != nil {
			return nil, out, err
		}
		if row.Template {
			out.Guest = &row
			out.noted("nothing needed doing: %s is already a template", g.named())

			return nil, out, nil
		}

		// asked of its node, as the cluster's list is a few seconds behind a guest that has just stopped
		now, err := guestState(ctx, r, g)
		switch {
		case err != nil:
			return nil, out, err
		case now != "stopped":
			return nil, out, fmt.Errorf("guest %s is %s, and only a stopped guest is made a template: guest_shutdown stops it", g.named(), now)
		}
		if in.DryRun {
			out.did("would make %s a template", "", g.named())

			return nil, out, nil
		}

		if g.Type == typeContainer {
			if _, err := r.pve.PostNodesByNodeLxcByVmidTemplate(ctx, g.Node, g.VMID); err != nil {
				return nil, out, fmt.Errorf("making %s a template: %w", g.named(), err)
			}
		} else {
			res, callErr := r.pve.PostNodesByNodeQemuByVmidTemplate(ctx, g.Node, g.VMID, pve.PostNodesByNodeQemuByVmidTemplateRequest{})
			if callErr != nil {
				return nil, out, fmt.Errorf("making %s a template: %w", g.named(), callErr)
			}
			if out.Task, err = followTask(ctx, r, res.Answer, "making "+g.named()+" a template", in.Wait, 2*time.Minute); err != nil {
				return nil, out, err
			}
		}
		out.did("", "made %s a template", g.named())
		out.Guest, err = listedAs(ctx, r, g.VMID, func(row guestRow, _ bool) bool { return row.Template })

		return nil, out, err
	})

	type guestDeleteIn struct {
		Guest      string `json:"guest"                 jsonschema:"the guest, by id (100) or by name where no other guest has it"`
		Purge      bool   `json:"purge,omitempty"       jsonschema:"take it out of every backup job, replication and high availability that names it too"`
		LooseDisks bool   `json:"loose_disks,omitempty" jsonschema:"remove too any disk of its id on an enabled storage that its settings do not name"`
		Wait       int    `json:"wait,omitempty"        jsonschema:"seconds to wait for it to be removed, at most 600; 120 unless given"`
		Confirm    bool   `json:"confirm,omitempty"     jsonschema:"remove it: without this the answer says what would go and nothing is removed"`
	}
	type guestDeleteOut struct {
		removal
		Task *taskRow `json:"task,omitempty" jsonschema:"the task that removes it, which task_get and task_log follow"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "guest_delete",
		Description: "Remove a stopped guest for good, with its disks and snapshots. Its backups stay where they are. A running or protected guest is refused, saying what to do first. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestDeleteIn) (*mcp.CallToolResult, guestDeleteOut, error) {
		out := guestDeleteOut{}
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		// asked of its node, as the cluster's list is a few seconds behind a guest that has just stopped
		now, err := guestState(ctx, r, g)
		if err != nil {
			return nil, out, err
		}
		if now == "running" || now == "paused" {
			return nil, out, fmt.Errorf("guest %s is %s, and only a stopped guest is removed: guest_shutdown or guest_stop stops it", g.named(), now)
		}
		config, err := guestConfig(ctx, r.pve, g)
		if err != nil {
			return nil, out, err
		}
		if config["protection"] == "1" {
			return nil, out, fmt.Errorf("guest %s is protected from being removed: guest_config_set with remove [\"protection\"] lets it be", g.named())
		}

		out.goes("the %s %s and its settings", kindName(g.Type), g.named())
		for _, k := range slices.Sorted(maps.Keys(config)) {
			if diskSetting.MatchString(k) && !strings.Contains(config[k], "media=cdrom") {
				out.goes("its disk %s, %s", k, config[k])
			}
		}
		if snaps, err := snapshotsOf(ctx, r, g); err == nil && len(snaps) > 0 {
			out.goes("its %d snapshots", len(snaps))
		}
		jobs, err := backupJobs(ctx, r)
		if err != nil {
			return nil, out, err
		}
		for _, j := range jobs {
			if j.Selection == "named" && slices.Contains(j.VMIDs, g.VMID) {
				if in.Purge {
					out.goes("its place in the backup job %s", j.ID)
				} else {
					out.Note = sentences(out.Note, fmt.Sprintf("the backup job %s names it, and fails on it once it is gone: purge takes it out", j.ID))
				}
			}
		}
		out.Note = sentences(out.Note, "its backups stay on their storage")
		if !in.Confirm {
			out.Note = sentences(out.Note, "nothing was removed: confirm removes it")

			return nil, out, nil
		}

		var upid *string
		if g.Type == typeContainer {
			res, callErr := r.pve.DeleteNodesByNodeLxcByVmid(ctx, g.Node, g.VMID, pve.DeleteNodesByNodeLxcByVmidOptions{Purge: &in.Purge, DestroyUnreferencedDisks: &in.LooseDisks})
			if callErr != nil {
				return nil, out, fmt.Errorf("removing %s: %w", g.named(), callErr)
			}
			upid = res.Answer
		} else {
			res, callErr := r.pve.DeleteNodesByNodeQemuByVmid(ctx, g.Node, g.VMID, pve.DeleteNodesByNodeQemuByVmidOptions{Purge: &in.Purge, DestroyUnreferencedDisks: &in.LooseDisks})
			if callErr != nil {
				return nil, out, fmt.Errorf("removing %s: %w", g.named(), callErr)
			}
			upid = res.Answer
		}
		if out.Task, err = followTask(ctx, r, upid, "removing "+g.named(), in.Wait, 2*time.Minute); err != nil {
			return nil, out, err
		}
		if out.Task.Ended == "" {
			out.Note = "the task was still running when the wait was over: task_get follows it"

			return nil, out, nil
		}
		out.done()
		out.Note = "its backups stay on their storage"

		return nil, out, nil
	})
}

package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A virtual machine made from one PVE did not make: an OVA file held on an import storage, or a guest on an ESXi host added as a storage.

// importDisk is the volume a disk of a guest to import is copied from, as PVE describes it: its volume id alone, or with its size beside it.
func importDisk(v any) string {
	switch d := v.(type) {
	case string:
		return d
	case map[string]any:
		if id, ok := d["volid"].(string); ok {
			return id
		}
	}

	return ""
}

// importCard is a network card of a guest to import as PVE takes it, on the bridge given, with the model and MAC address the source gives it.
func importCard(v any, bridge string) string {
	parts := []string{}
	if c, ok := v.(map[string]any); ok {
		for _, k := range []string{"model", "macaddr"} {
			if s, ok := c[k].(string); ok && s != "" {
				parts = append(parts, k+"="+s)
			}
		}
	}

	return strings.Join(append(parts, "bridge="+bridge), ",")
}

// importSettings are the settings PVE says to make a guest to import with, as text, its disks copied to the storage given and its cards on the bridge.
func importSettings(meta *pve.GetNodesByNodeStorageByStorageImportMetadataAnswer, storage, bridge string) map[string]string {
	raw := map[string]json.RawMessage{}
	for k, v := range meta.CreateArgs {
		b, _ := json.Marshal(v)
		raw[k] = b
	}
	settings := settingsOf(raw)

	for key, d := range meta.Disks {
		if volume := importDisk(d); volume != "" {
			settings[key] = storage + ":0,import-from=" + volume
		}
	}
	for key, c := range meta.Net {
		settings[key] = importCard(c, bridge)
	}

	return settings
}

// workingStorage is an error when the source is an OVA and the storage its disks are unpacked to on the way holds no disk images, as PVE needs.
func workingStorage(ctx context.Context, r *registry, volume, storage string) error {
	if !strings.HasSuffix(strings.ToLower(volume), ".ova") {
		return nil
	}
	s, err := findStorage(ctx, r, storage)
	switch {
	case err != nil:
		return err
	case !slices.Contains(s.Content, "images"):
		return fmt.Errorf("%s holds no disk images, and an OVA's disks are unpacked to one that does on the way: give working_storage, a storage in a folder that holds them", storage)
	}

	return nil
}

func registerGuestImport(r *registry) {
	type guestImportIn struct {
		Source   string            `json:"source"                    jsonschema:"what to import, by its volume: an OVA file on an import storage, local:import/web.ova, or a guest on an ESXi storage, esxi1:ha-datacenter/datastore1/web/web.vmx"`
		Storage  string            `json:"storage"                   jsonschema:"the storage its disks are copied to: local-lvm"`
		Node     string            `json:"node,omitempty"            jsonschema:"the node to make it on, which must see the source's storage; needed when the cluster has more than one"`
		Name     string            `json:"name,omitempty"            jsonschema:"its name; the source's unless given"`
		VMID     int64             `json:"vmid,omitempty"            jsonschema:"its id; the next free one unless given"`
		Bridge   string            `json:"bridge,omitempty"          jsonschema:"the bridge its network cards go on; vmbr0 unless given"`
		Working  string            `json:"working_storage,omitempty" jsonschema:"for an OVA, a storage in a folder that holds disk images, which its disks are unpacked to on the way; the source's storage unless given"`
		Settings map[string]string `json:"settings,omitempty"        jsonschema:"settings to have in place of the source's, by PVE's names: {\"cores\": \"2\", \"ostype\": \"l26\"}"`
		Start    bool              `json:"start,omitempty"           jsonschema:"start it once it is made"`
		Wait     int               `json:"wait,omitempty"            jsonschema:"seconds to wait for it to be made, at most 600; 600 unless given, as its disks are copied whole"`
		DryRun   bool              `json:"dry_run,omitempty"         jsonschema:"say what would be made and make nothing"`
	}
	type guestImportOut struct {
		madeOut
		Warnings []string `json:"warnings,omitempty" jsonschema:"what PVE says it could not carry over from the source, to check once it is made"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_import",
		Description: "Make a virtual machine from an OVA file on an import storage, or from a guest on an ESXi host added as a storage, with the settings PVE reads from it and its disks copied whole. A dry run shows those settings, and what PVE could not carry over, without making anything.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in guestImportIn) (*mcp.CallToolResult, guestImportOut, error) {
		out := guestImportOut{Changes: []string{}, DryRun: in.DryRun}
		from, volume, ok := strings.Cut(in.Source, ":")
		switch {
		case !ok || from == "":
			return nil, out, fmt.Errorf("source %q: give its volume, with its storage before the colon: local:import/web.ova", in.Source)
		case in.Storage == "":
			return nil, out, errors.New("storage is required: the storage its disks are copied to, as local-lvm")
		}
		asked, err := merged(in.Settings, nil)
		if err != nil {
			return nil, out, err
		}
		node, err := nodeFor(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}
		if err := workingStorage(ctx, r, volume, cmp.Or(in.Working, from)); err != nil {
			return nil, out, err
		}

		// PVE takes the volume here without its storage in front
		res, err := r.pve.GetNodesByNodeStorageByStorageImportMetadata(ctx, node, from, pve.GetNodesByNodeStorageByStorageImportMetadataOptions{Volume: volume})
		switch {
		case err != nil:
			return nil, out, fmt.Errorf("reading what %s holds: %w", in.Source, err)
		case res.Answer == nil:
			return nil, out, fmt.Errorf("PVE says nothing of %s", in.Source)
		case res.Answer.Type != "" && res.Answer.Type != "vm":
			return nil, out, fmt.Errorf("%s holds a %s, and only a virtual machine is imported", in.Source, res.Answer.Type)
		}
		for _, w := range res.Answer.Warnings {
			out.Warnings = append(out.Warnings, strings.TrimSpace(strings.Join([]string{w.Type, w.Key, w.Value}, " ")))
		}
		slices.Sort(out.Warnings)

		settings := importSettings(res.Answer, in.Storage, cmp.Or(in.Bridge, "vmbr0"))
		maps.Copy(settings, asked)
		if in.Name != "" {
			settings["name"] = in.Name
		}
		if in.Working != "" {
			settings["import-working-storage"] = in.Working
		}
		name := settings["name"]
		if name == "" {
			return nil, out, fmt.Errorf("%s gives no name: give one", in.Source)
		}
		if out.Guest, err = idFree(ctx, r, in.VMID, name, typeVM); err != nil || out.Guest != nil {
			if out.Guest != nil {
				out.noted("nothing needed doing: the virtual machine %d (%s) is already there, on %s", out.Guest.VMID, out.Guest.Name, out.Guest.Node)
			}

			return nil, out, err
		}
		vmid := in.VMID
		if vmid == 0 {
			if vmid, err = nextID(ctx, r); err != nil {
				return nil, out, err
			}
		}
		g := guestRef{VMID: vmid, Name: name, Type: typeVM, Node: node}
		if in.DryRun {
			out.did("would make the virtual machine %s on %s from %s, with %s", "", g.named(), node, in.Source, settingsSaid(settings))

			return nil, out, nil
		}

		settings["vmid"] = strconv.FormatInt(vmid, 10)
		if in.Start {
			settings["start"] = "1"
		}
		var upid string
		if err := settingsCall(ctx, r.pve, http.MethodPost, "/nodes/"+node+"/qemu", settings, &upid); err != nil {
			return nil, out, fmt.Errorf("making the virtual machine %s from %s: %w", g.named(), in.Source, err)
		}
		out.Task, err = followTask(ctx, r, &upid, "making "+g.named()+" from "+in.Source, in.Wait, 10*time.Minute)
		if err != nil {
			return nil, out, err
		}
		out.did("", "made the virtual machine %s on %s from %s", g.named(), node, in.Source)
		out.stillRunning(out.Task)
		out.Guest, err = shown(ctx, r, &out.changed, vmid, name)

		return nil, out, err
	})
}

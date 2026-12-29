package tools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The container templates: those Proxmox offers to download, and those the storages hold, which guest_create makes a container from.

// templateRow is a container template: one Proxmox offers, one a storage holds, or both.
type templateRow struct {
	Template    string   `json:"template"              jsonschema:"its file's name, which template_download takes"`
	Section     string   `json:"section,omitempty"     jsonschema:"system for a plain distribution, turnkeylinux for a ready-made application; none for one only a storage holds"`
	OS          string   `json:"os,omitempty"          jsonschema:"the distribution it is: debian, ubuntu, alpine and the like"`
	Version     string   `json:"version,omitempty"     jsonschema:"its version"`
	Description string   `json:"description,omitempty" jsonschema:"what it is, in a line"`
	Offered     bool     `json:"offered"               jsonschema:"whether Proxmox offers it to download"`
	Downloaded  []string `json:"downloaded"            jsonschema:"where it is held, as the ids guest_create takes as template: local:vztmpl/debian-13-standard_13.1-2_amd64.tar.zst"`
}

// heldTemplates are the container templates the storages hold, by file name, each as the ids it is held under.
func heldTemplates(ctx context.Context, r *registry, node string) (map[string][]string, error) {
	storages, err := storageRows(ctx, r)
	if err != nil {
		return nil, err
	}

	held := map[string][]string{}
	for _, s := range storages {
		if !slices.Contains(s.Content, "vztmpl") || !s.Enabled {
			continue
		}
		nodes, err := nodesReaching(ctx, r, s, node)
		if err != nil {
			continue
		}
		for _, n := range nodes {
			res, err := r.pve.GetNodesByNodeStorageByStorageContent(ctx, n, s.Storage, pve.GetNodesByNodeStorageByStorageContentOptions{Content: "vztmpl"})
			if err != nil {
				return nil, fmt.Errorf("listing the templates on %s on %s: %w", s.Storage, n, err)
			}
			for _, item := range res.Answer {
				name := item.Volid[strings.LastIndex(item.Volid, "/")+1:]
				if !slices.Contains(held[name], item.Volid) {
					held[name] = append(held[name], item.Volid)
				}
			}
		}
	}

	return held, nil
}

// offeredTemplates are the container templates Proxmox offers, as a node that is up reads its list.
func offeredTemplates(ctx context.Context, r *registry, node string) ([]pve.GetNodesByNodeAplinfoAnswer, error) {
	if node == "" {
		online, err := onlineNodes(ctx, r)
		if err != nil {
			return nil, err
		}
		if len(online) == 0 {
			return nil, errors.New("no node is up to read Proxmox's list of templates")
		}
		node = online[0]
	}

	res, err := r.pve.GetNodesByNodeAplinfo(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("reading the templates Proxmox offers, on %s: %w", node, err)
	}

	return res.Answer, nil
}

func registerTemplateTools(r *registry) {
	type templateListIn struct {
		Node       string `json:"node,omitempty"       jsonschema:"only what this node holds; every node unless given"`
		Name       string `json:"name,omitempty"       jsonschema:"only templates whose name holds this, in any case: debian, alpine-3"`
		Section    string `json:"section,omitempty"    jsonschema:"only those of this section: system or turnkeylinux"`
		Downloaded bool   `json:"downloaded,omitempty" jsonschema:"only those a storage holds"`
		mcpregistry.PageIn
	}
	type templateListOut struct {
		Templates []templateRow `json:"templates" jsonschema:"by name"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "template_list",
		Description: "List the container templates: those Proxmox offers to download, by distribution and version, and where each is held already. guest_create makes a container from one held; template_download fetches one offered.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in templateListIn) (*mcp.CallToolResult, templateListOut, error) {
		offered, err := offeredTemplates(ctx, r, in.Node)
		if err != nil {
			return nil, templateListOut{}, err
		}
		held, err := heldTemplates(ctx, r, in.Node)
		if err != nil {
			return nil, templateListOut{}, err
		}

		byName := map[string]templateRow{}
		for _, t := range offered {
			byName[t.Template] = templateRow{Template: t.Template, Section: t.Section, OS: t.Os, Version: t.Version, Description: t.Headline, Offered: true, Downloaded: []string{}}
		}
		for name, ids := range held {
			t, ok := byName[name]
			if !ok {
				t = templateRow{Template: name, Downloaded: []string{}}
			}
			t.Downloaded = append(t.Downloaded, ids...)
			slices.Sort(t.Downloaded)
			byName[name] = t
		}

		rows := []templateRow{}
		for _, t := range byName {
			if (in.Name != "" && !strings.Contains(strings.ToLower(t.Template), strings.ToLower(in.Name))) || (in.Section != "" && t.Section != in.Section) || (in.Downloaded && len(t.Downloaded) == 0) {
				continue
			}
			rows = append(rows, t)
		}
		sortedBy(rows, func(t templateRow) string { return t.Template })

		out := templateListOut{}
		out.Templates, out.PageOut = mcpregistry.Page(rows, in.PageIn)

		return nil, out, nil
	})

	type templateDownloadIn struct {
		Template string `json:"template"          jsonschema:"the template's name as template_list gives it, or the start of one, alpine- or debian-13, for the newest that starts so"`
		Storage  string `json:"storage"           jsonschema:"the storage to keep it on, which must hold container templates (vztmpl): local, most often"`
		Node     string `json:"node,omitempty"    jsonschema:"the node to fetch it to, for a storage that is not shared; needed when the cluster has more than one"`
		Wait     int    `json:"wait,omitempty"    jsonschema:"seconds to wait for it to be fetched, at most 600; 300 unless given"`
		DryRun   bool   `json:"dry_run,omitempty" jsonschema:"say what would be fetched and fetch nothing"`
	}
	type templateDownloadOut struct {
		changed
		VolID string   `json:"volid"          jsonschema:"the id it is held under, which guest_create takes as template"`
		Task  *taskRow `json:"task,omitempty" jsonschema:"the task that fetched it, which task_get and task_log follow"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "template_download",
		Description: "Fetch a container template Proxmox offers onto a storage, for guest_create to make containers from. Give the start of a name for the newest that starts so. One already on that storage is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in templateDownloadIn) (*mcp.CallToolResult, templateDownloadOut, error) {
		out := templateDownloadOut{Changes: []string{}, DryRun: in.DryRun}
		want := strings.TrimSpace(in.Template)
		if want == "" {
			return nil, out, errors.New("template is required: a name template_list gives, or the start of one")
		}
		s, err := findStorage(ctx, r, in.Storage)
		if err != nil {
			return nil, out, err
		}
		if !slices.Contains(s.Content, "vztmpl") {
			return nil, out, fmt.Errorf("storage %s does not hold container templates, it holds %s: give one that holds vztmpl", s.Storage, strings.Join(s.Content, ", "))
		}
		node, err := nodeFor(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}

		offered, err := offeredTemplates(ctx, r, node)
		if err != nil {
			return nil, out, err
		}
		template := ""
		for _, t := range offered {
			// the newest of those that start so, and of the machines' own kind where Proxmox offers more than one
			if (t.Template == want || strings.HasPrefix(t.Template, want)) && !strings.Contains(t.Template, "_arm64") && t.Template > template {
				template = t.Template
			}
		}
		if template == "" {
			return nil, out, fmt.Errorf("no container template Proxmox offers is named %q or starts so: template_list lists those it offers", want)
		}

		out.VolID = s.Storage + ":vztmpl/" + template
		held, err := heldTemplates(ctx, r, node)
		if err != nil {
			return nil, out, err
		}
		if slices.Contains(held[template], out.VolID) {
			out.noted("nothing needed doing: %s is already on %s", template, s.Storage)

			return nil, out, nil
		}
		if in.DryRun {
			out.did("would fetch %s onto %s, on %s", "", template, s.Storage, node)

			return nil, out, nil
		}

		res, err := r.pve.PostNodesByNodeAplinfo(ctx, node, pve.PostNodesByNodeAplinfoRequest{Storage: s.Storage, Template: template})
		if err != nil {
			return nil, out, fmt.Errorf("fetching %s: %w", template, err)
		}
		if out.Task, err = followTask(ctx, r, res.Answer, "fetching "+template, in.Wait, 5*time.Minute); err != nil {
			return nil, out, err
		}
		out.did("", "fetched %s onto %s, on %s", template, s.Storage, node)
		out.stillRunning(out.Task)

		return nil, out, nil
	})
}

package tools

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A virtual machine's cloud-init: the user, keys and network settings a machine set up by cloud-init reads from a drive PVE makes it at start. A
// change to them while it runs waits until the drive is made again.

// cloudinitRow is one cloud-init setting.
type cloudinitRow struct {
	Setting string `json:"setting"           jsonschema:"its name, as guest_config_set takes it: ciuser, sshkeys, ipconfig0 and the like"`
	Value   string `json:"value,omitempty"   jsonschema:"as the drive holds it now; a password is shown as stars"`
	Pending string `json:"pending,omitempty" jsonschema:"as it is to be once guest_cloudinit_update makes the drive again"`
	Removed bool   `json:"removed,omitempty" jsonschema:"whether it is to be taken away once the drive is made again"`
}

// cloudinitShown are what each of PVE's generated cloud-init files is called, by what guest_cloudinit_get takes.
var cloudinitShown = []string{"user", "network", "meta", "vendor"}

// passwordLine is a line of the user file that holds the password, as a hash, which is never shown.
var passwordLine = regexp.MustCompile(`(?m)^(\s*(?:password|passwd|hashed_passwd):\s*).+$`)

// cloudinitOf is a virtual machine's cloud-init settings, and an error saying how to add a drive when it has none.
func cloudinitOf(ctx context.Context, r *registry, g guestRef) ([]cloudinitRow, error) {
	if g.Type == typeContainer {
		return nil, fmt.Errorf("%s is a container, which has no cloud-init: only a virtual machine does", g.named())
	}
	config, err := guestConfig(ctx, r.pve, g)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(slices.Collect(maps.Values(config)), func(v string) bool { return strings.Contains(v, "cloudinit") }) {
		return nil, fmt.Errorf("%s has no cloud-init drive: guest_config_set adds one, such as ide2 set to local-lvm:cloudinit", g.named())
	}

	res, err := r.pve.GetNodesByNodeQemuByVmidCloudinit(ctx, g.Node, g.VMID)
	if err != nil {
		return nil, fmt.Errorf("reading the cloud-init of %s: %w", g.named(), err)
	}
	rows := make([]cloudinitRow, 0, len(res.Answer))
	for _, c := range res.Answer {
		row := cloudinitRow{Setting: c.Key, Value: c.Value, Pending: c.Pending, Removed: c.Delete == 1}
		// PVE keeps the keys written as in an address, %20 for a space
		if c.Key == "sshkeys" {
			row.Value, row.Pending = unescaped(row.Value), unescaped(row.Pending)
		}
		rows = append(rows, row)
	}
	sortedBy(rows, func(c cloudinitRow) string { return c.Setting })

	return rows, nil
}

// waitingRows are the settings that wait for the drive to be made again.
func waitingRows(rows []cloudinitRow) []string {
	out := []string{}
	for _, c := range rows {
		switch {
		case c.Removed:
			out = append(out, "take away "+c.Setting)
		case c.Pending != "":
			out = append(out, fmt.Sprintf("set %s to %s", c.Setting, c.Pending))
		}
	}

	return out
}

func registerCloudinitTools(r *registry) {
	type cloudinitGetIn struct {
		Guest string `json:"guest"          jsonschema:"the virtual machine, by id (100) or by name where no other guest has it"`
		Show  string `json:"show,omitempty" jsonschema:"also show the file PVE makes for the machine from them: user, network, meta or vendor"`
	}
	type cloudinitGetOut struct {
		Guest    string         `json:"guest"`
		Settings []cloudinitRow `json:"settings"       jsonschema:"each cloud-init setting, by name"`
		Waiting  []string       `json:"waiting"        jsonschema:"each change that waits for the drive to be made again, which guest_cloudinit_update does"`
		File     string         `json:"file,omitempty" jsonschema:"the file asked for, as PVE makes it; a password is left out"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "guest_cloudinit_get",
		Description: "Read a virtual machine's cloud-init settings: its user, keys and network as its drive holds them, each change that waits for the drive to be made again, and on asking the file PVE makes from them.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in cloudinitGetIn) (*mcp.CallToolResult, cloudinitGetOut, error) {
		out := cloudinitGetOut{Guest: in.Guest}
		if in.Show != "" && !slices.Contains(cloudinitShown, in.Show) {
			return nil, out, fmt.Errorf("show %q: PVE makes the files %s", in.Show, strings.Join(cloudinitShown, ", "))
		}
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		out.Guest = g.named()
		if out.Settings, err = cloudinitOf(ctx, r, g); err != nil {
			return nil, out, err
		}
		out.Waiting = waitingRows(out.Settings)

		if in.Show != "" {
			res, err := r.pve.GetNodesByNodeQemuByVmidCloudinitDump(ctx, g.Node, g.VMID, pve.GetNodesByNodeQemuByVmidCloudinitDumpOptions{Type: in.Show})
			if err != nil {
				return nil, out, fmt.Errorf("reading the %s file of %s: %w", in.Show, g.named(), err)
			}
			if res.Answer != nil {
				out.File = passwordLine.ReplaceAllString(*res.Answer, "${1}(left out)")
			}
		}

		return nil, out, nil
	})

	type cloudinitUpdateIn struct {
		Guest  string `json:"guest"             jsonschema:"the virtual machine, by id (100) or by name where no other guest has it"`
		DryRun bool   `json:"dry_run,omitempty" jsonschema:"say what would change and change nothing"`
	}
	type cloudinitUpdateOut struct {
		changed
		Settings []cloudinitRow `json:"settings,omitempty" jsonschema:"each cloud-init setting once the drive is made again"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "guest_cloudinit_update",
		Description: "Make a running virtual machine's cloud-init drive again, with the changes that wait for it. The machine reads the drive when it next starts; a stopped one has its drive made at start anyway.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in cloudinitUpdateIn) (*mcp.CallToolResult, cloudinitUpdateOut, error) {
		out := cloudinitUpdateOut{Changes: []string{}, DryRun: in.DryRun}
		g, err := findGuest(ctx, r, in.Guest)
		if err != nil {
			return nil, out, err
		}
		rows, err := cloudinitOf(ctx, r, g)
		if err != nil {
			return nil, out, err
		}

		todo := waitingRows(rows)
		if len(todo) == 0 {
			out.noted("nothing needed doing: the cloud-init drive of %s already holds every setting", g.named())
			out.Settings = rows

			return nil, out, nil
		}
		for _, change := range todo {
			out.did("would %s", "%s", change)
		}
		if in.DryRun {
			return nil, out, nil
		}

		if _, err := r.pve.PutNodesByNodeQemuByVmidCloudinit(ctx, g.Node, g.VMID); err != nil {
			return nil, out, fmt.Errorf("making the cloud-init drive of %s again: %w", g.named(), err)
		}
		out.noted("%s reads the drive when it next starts: guest_reboot restarts it", g.named())
		out.Settings, err = cloudinitOf(ctx, r, g)

		return nil, out, err
	})
}

// unescaped is text written as in an address as it reads, or as it is when it is not.
func unescaped(text string) string {
	if plain, err := url.QueryUnescape(text); err == nil {
		return plain
	}

	return text
}

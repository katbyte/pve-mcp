package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The resource pools, which group guests and storages so that who may do what is given once for them all.

// poolName is what PVE takes as a pool's name.
var poolName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// poolGuest is a guest in a pool.
type poolGuest struct {
	VMID   int64  `json:"vmid"`
	Name   string `json:"name"`
	Type   string `json:"type"   jsonschema:"qemu for a virtual machine, lxc for a container"`
	Node   string `json:"node"`
	Status string `json:"status"`
}

// poolRow is a pool and what is in it.
type poolRow struct {
	Pool     string      `json:"pool"              jsonschema:"the pool's name"`
	Comment  string      `json:"comment,omitempty" jsonschema:"what it is for, as written"`
	Guests   []poolGuest `json:"guests"            jsonschema:"the guests in it, by id"`
	Storages []string    `json:"storages"          jsonschema:"the storages in it"`
}

// poolOf is a pool and what is in it, and whether there is one of that name.
func poolOf(ctx context.Context, r *registry, name string) (poolRow, bool, error) {
	res, err := r.pve.GetPools(ctx, pve.GetPoolsOptions{Poolid: name})
	if err != nil {
		if client.IsNotFound(err) || strings.Contains(err.Error(), "does not exist") {
			return poolRow{}, false, nil
		}

		return poolRow{}, false, fmt.Errorf("reading the pool %s: %w", name, err)
	}
	at := slices.IndexFunc(res.Answer, func(p pve.GetPoolsAnswer) bool { return p.Poolid == name })
	if at < 0 {
		return poolRow{}, false, nil
	}

	// a pool's list of what it holds gives a guest's id and node, and the cluster's list of guests its name and state
	guests, err := guestRows(ctx, r)
	if err != nil {
		return poolRow{}, false, err
	}
	p := res.Answer[at]
	row := poolRow{Pool: p.Poolid, Comment: strings.TrimSpace(p.Comment), Guests: []poolGuest{}, Storages: []string{}}
	for _, m := range p.Members {
		switch m.Type {
		case typeVM, typeContainer:
			g := poolGuest{VMID: m.Vmid, Type: m.Type, Node: m.Node}
			if at := slices.IndexFunc(guests, func(row guestRow) bool { return row.VMID == m.Vmid }); at >= 0 {
				g.Name, g.Status = guests[at].Name, guests[at].Status
			}
			row.Guests = append(row.Guests, g)
		case "storage":
			if !slices.Contains(row.Storages, m.Storage) {
				row.Storages = append(row.Storages, m.Storage)
			}
		}
	}
	sortedBy(row.Guests, func(g poolGuest) int64 { return g.VMID })
	slices.Sort(row.Storages)

	return row, true, nil
}

// poolNames are the cluster's pools, by name.
func poolNames(ctx context.Context, r *registry) ([]string, error) {
	res, err := r.pve.GetPools(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the pools: %w", err)
	}

	names := make([]string, 0, len(res.Answer))
	for _, p := range res.Answer {
		names = append(names, p.Poolid)
	}
	slices.Sort(names)

	return names, nil
}

// findPool is a pool by name; one there is none of is refused, naming those there are.
func findPool(ctx context.Context, r *registry, name string) (poolRow, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return poolRow{}, errors.New("pool is required: a pool's name, as pool_list gives it")
	}
	row, ok, err := poolOf(ctx, r, name)
	if err != nil || ok {
		return row, err
	}

	names, err := poolNames(ctx, r)
	if err != nil {
		return poolRow{}, err
	}

	return poolRow{}, fmt.Errorf("there is no pool %q: there are %s", name, cmp.Or(strings.Join(names, ", "), "none"))
}

// guestIDs are guests named by id or name, as the ids PVE takes joined by commas, and as named in a sentence.
func guestIDs(ctx context.Context, r *registry, guests []string) (ids string, named []string, err error) {
	parts := []string{}
	for _, g := range guests {
		ref, err := findGuest(ctx, r, g)
		if err != nil {
			return "", nil, err
		}
		parts = append(parts, strconv.FormatInt(ref.VMID, 10))
		named = append(named, ref.named())
	}

	return strings.Join(parts, ","), named, nil
}

// storagesNamed are storages checked to be in the cluster, joined by commas as PVE takes them.
func storagesNamed(ctx context.Context, r *registry, storages []string) (string, error) {
	for _, s := range storages {
		if _, err := findStorage(ctx, r, s); err != nil {
			return "", err
		}
	}

	return strings.Join(storages, ","), nil
}

func registerPoolTools(r *registry) {
	type poolListIn struct {
		mcpregistry.PageIn
	}
	type poolListOut struct {
		Pools []poolRow `json:"pools" jsonschema:"by name"`
		mcpregistry.PageOut
	}
	add(r, readTool, &mcp.Tool{
		Name:        "pool_list",
		Description: "List the resource pools, each with the guests and storages in it. A pool groups them so that who may use them is given once; a backup job can take a pool's guests.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in poolListIn) (*mcp.CallToolResult, poolListOut, error) {
		names, err := poolNames(ctx, r)
		if err != nil {
			return nil, poolListOut{}, err
		}

		out := poolListOut{}
		page, pageOut := mcpregistry.Page(names, in.PageIn)
		out.Pools, out.PageOut = make([]poolRow, 0, len(page)), pageOut
		for _, name := range page {
			row, _, err := poolOf(ctx, r, name)
			if err != nil {
				return nil, out, err
			}
			out.Pools = append(out.Pools, row)
		}

		return nil, out, nil
	})

	type poolGetIn struct {
		Pool string `json:"pool" jsonschema:"the pool's name, as pool_list gives it"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "pool_get",
		Description: "Describe one resource pool: what it is for, and the guests, with where each runs and whether it is up, and the storages in it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in poolGetIn) (*mcp.CallToolResult, poolRow, error) {
		row, err := findPool(ctx, r, in.Pool)

		return nil, row, err
	})

	type poolCreateIn struct {
		Pool     string   `json:"pool"               jsonschema:"the new pool's name: letters, digits, dots, dashes and underscores"`
		Comment  string   `json:"comment,omitempty"  jsonschema:"what it is for"`
		Guests   []string `json:"guests,omitempty"   jsonschema:"guests to put in it, by id or name; a guest in another pool is refused, which pool_set with move moves"`
		Storages []string `json:"storages,omitempty" jsonschema:"storages to put in it"`
		DryRun   bool     `json:"dry_run,omitempty"  jsonschema:"say what would be made and make nothing"`
	}
	type poolChangeOut struct {
		changed
		Pool *poolRow `json:"pool,omitempty" jsonschema:"the pool as it is now; none on a dry run"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "pool_create",
		Description: "Make a resource pool, and put guests and storages in it. A pool of that name already there is left as it is; pool_set changes one.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in poolCreateIn) (*mcp.CallToolResult, poolChangeOut, error) {
		out := poolChangeOut{Changes: []string{}, DryRun: in.DryRun}
		name := strings.TrimSpace(in.Pool)
		if !poolName.MatchString(name) {
			return nil, out, fmt.Errorf("pool %q: a name is letters, digits, dots, dashes and underscores, starting with a letter or digit", in.Pool)
		}
		if have, ok, err := poolOf(ctx, r, name); err != nil || ok {
			if ok {
				out.Pool = &have
				out.noted("nothing needed doing: the pool %s is already there, and pool_set changes it", name)
			}

			return nil, out, err
		}
		vms, guests, err := guestIDs(ctx, r, in.Guests)
		if err != nil {
			return nil, out, err
		}
		storages, err := storagesNamed(ctx, r, in.Storages)
		if err != nil {
			return nil, out, err
		}

		out.did("would make the pool %s", "made the pool %s", name)
		if len(guests) > 0 {
			out.did("would put %s in it", "put %s in it", strings.Join(guests, ", "))
		}
		if storages != "" {
			out.did("would put the storage %s in it", "put the storage %s in it", strings.Join(in.Storages, ", "))
		}
		if in.DryRun {
			return nil, out, nil
		}

		if _, err := r.pve.PostPools(ctx, pve.PostPoolsRequest{Poolid: name, Comment: in.Comment}); err != nil {
			return nil, poolChangeOut{Changes: []string{}}, fmt.Errorf("making the pool %s: %w", name, err)
		}
		if vms != "" || storages != "" {
			if _, err := r.pve.PutPools(ctx, pve.PutPoolsRequest{Poolid: name, Vms: vms, Storage: storages}); err != nil {
				return nil, out, fmt.Errorf("the pool %s is made, and putting what was asked in it failed: %w", name, err)
			}
		}
		row, _, err := poolOf(ctx, r, name)
		out.Pool = &row

		return nil, out, err
	})

	type poolSetIn struct {
		Pool           string   `json:"pool"                      jsonschema:"the pool's name, as pool_list gives it"`
		Comment        *string  `json:"comment,omitempty"         jsonschema:"what it is for; empty takes it away"`
		AddGuests      []string `json:"add_guests,omitempty"      jsonschema:"guests to put in it, by id or name"`
		RemoveGuests   []string `json:"remove_guests,omitempty"   jsonschema:"guests to take out of it, by id or name"`
		AddStorages    []string `json:"add_storages,omitempty"    jsonschema:"storages to put in it"`
		RemoveStorages []string `json:"remove_storages,omitempty" jsonschema:"storages to take out of it"`
		Move           bool     `json:"move,omitempty"            jsonschema:"move a guest that is in another pool; without this one is refused"`
		DryRun         bool     `json:"dry_run,omitempty"         jsonschema:"say what would change and change nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "pool_set",
		Description: "Change a resource pool: what it is for, and the guests and storages in it. A guest in another pool is moved only with move. What is already as asked is left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in poolSetIn) (*mcp.CallToolResult, poolChangeOut, error) {
		out := poolChangeOut{Changes: []string{}, DryRun: in.DryRun}
		have, err := findPool(ctx, r, in.Pool)
		if err != nil {
			return nil, out, err
		}
		in.AddGuests, in.RemoveGuests = except(ctx, r, have, in.AddGuests, true), except(ctx, r, have, in.RemoveGuests, false)
		in.AddStorages = slices.DeleteFunc(slices.Clone(in.AddStorages), func(s string) bool { return slices.Contains(have.Storages, s) })
		in.RemoveStorages = slices.DeleteFunc(slices.Clone(in.RemoveStorages), func(s string) bool { return !slices.Contains(have.Storages, s) })

		addVMs, adding, err := guestIDs(ctx, r, in.AddGuests)
		if err != nil {
			return nil, out, err
		}
		removeVMs, removing, err := guestIDs(ctx, r, in.RemoveGuests)
		if err != nil {
			return nil, out, err
		}
		addStorages, err := storagesNamed(ctx, r, in.AddStorages)
		if err != nil {
			return nil, out, err
		}
		comment, newComment := false, ""
		if in.Comment != nil {
			newComment = strings.TrimSpace(*in.Comment)
			comment = newComment != have.Comment
		}
		if comment {
			out.did("would set what it is for to %q", "set what it is for to %q", newComment)
		}
		if len(adding) > 0 {
			out.did("would put %s in it", "put %s in it", strings.Join(adding, ", "))
		}
		if addStorages != "" {
			out.did("would put the storage %s in it", "put the storage %s in it", strings.Join(in.AddStorages, ", "))
		}
		if len(removing) > 0 {
			out.did("would take %s out of it", "took %s out of it", strings.Join(removing, ", "))
		}
		if len(in.RemoveStorages) > 0 {
			out.did("would take the storage %s out of it", "took the storage %s out of it", strings.Join(in.RemoveStorages, ", "))
		}
		if len(out.Changes) == 0 {
			out.Pool = &have
			out.noted("nothing needed doing: the pool %s is already as asked", have.Pool)

			return nil, out, nil
		}
		if in.DryRun {
			return nil, out, nil
		}

		if comment || addVMs != "" || addStorages != "" {
			// sent by PVE's names, as the client's record leaves out an empty comment, which is how one is taken away
			send := map[string]any{"poolid": have.Pool}
			if comment {
				send["comment"] = newComment
			}
			if addVMs != "" {
				send["vms"] = addVMs
			}
			if addStorages != "" {
				send["storage"] = addStorages
			}
			if in.Move {
				send["allow-move"] = true
			}
			if err := settingsCall(ctx, r.pve, http.MethodPut, "/pools", send, nil); err != nil {
				return nil, out, fmt.Errorf("changing the pool %s: %w", have.Pool, err)
			}
		}
		if removeVMs != "" || len(in.RemoveStorages) > 0 {
			if _, err := r.pve.PutPools(ctx, pve.PutPoolsRequest{Poolid: have.Pool, Vms: removeVMs, Storage: strings.Join(in.RemoveStorages, ","), Delete: new(client.Flag(true))}); err != nil {
				return nil, out, fmt.Errorf("taking out of the pool %s: %w", have.Pool, err)
			}
		}
		row, _, err := poolOf(ctx, r, have.Pool)
		out.Pool = &row

		return nil, out, err
	})

	type poolDeleteIn struct {
		Pool    string `json:"pool"              jsonschema:"the pool's name, as pool_list gives it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and nothing is removed"`
	}
	type poolDeleteOut struct {
		Pool string `json:"pool" jsonschema:"the pool removed"`
		removal
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "pool_delete",
		Description: "Remove an empty resource pool, and who may use it with it. The guests and storages it held are not touched: a pool with any in it is refused, and pool_set takes them out. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in poolDeleteIn) (*mcp.CallToolResult, poolDeleteOut, error) {
		have, err := findPool(ctx, r, in.Pool)
		out := poolDeleteOut{Pool: have.Pool}
		if err != nil {
			return nil, out, err
		}
		if len(have.Guests) > 0 || len(have.Storages) > 0 {
			return nil, out, fmt.Errorf("the pool %s holds %d guests and %d storages, and only an empty pool is removed: pool_set with remove_guests and remove_storages takes them out", have.Pool, len(have.Guests), len(have.Storages))
		}

		out.goes("the pool %s, and who may use what it holds as given on it", have.Pool)
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if _, err := r.pve.DeletePools(ctx, pve.DeletePoolsOptions{Poolid: have.Pool}); err != nil {
			return nil, out, fmt.Errorf("removing the pool %s: %w", have.Pool, err)
		}
		out.done()

		return nil, out, nil
	})
}

// except are the guests asked to be put in a pool or taken out that need it: those not in it already, or those in it. A guest that is not found is
// kept, for guestIDs to refuse by name.
func except(ctx context.Context, r *registry, p poolRow, guests []string, adding bool) []string {
	out := []string{}
	for _, g := range guests {
		ref, err := findGuest(ctx, r, g)
		if err != nil {
			out = append(out, g)

			continue
		}
		in := slices.ContainsFunc(p.Guests, func(m poolGuest) bool { return m.VMID == ref.VMID })
		if in != adding {
			out = append(out, g)
		}
	}

	return out
}

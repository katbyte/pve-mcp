package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/katbyte/pve-mcp/sdk/pve"
)

// Instructions are what a client is told on connecting, after what go-kt says of every server: the rules that hold between these tools, said once so
// that no tool's description has to.
var Instructions = []string{
	"Every list takes limit (100 unless given, 1000 at most) and offset, and answers total, offset and, while there is another page, the next_offset to pass back as offset.",
	"A guest is a virtual machine (type qemu) or a container (type lxc), named by its id (vmid), which is unique across the cluster; a node by its host name.",
	"Sizes are in bytes and times in RFC 3339, in UTC. Anything that takes a while, a backup or a start, is a task with an id (upid) that task_get and task_log follow.",
	"Backups name a guest as Proxmox Backup Server does, backup_type vm or ct and backup_id the guest's id, so a pbs MCP server's tools can be asked about the same backups.",
}

// when is a moment PVE gives in seconds since 1970, as RFC 3339 in UTC, or "" for none.
func when(seconds int64) string {
	if seconds <= 0 {
		return ""
	}

	return time.Unix(seconds, 0).UTC().Format(time.RFC3339)
}

// guestTypes are PVE's names for its two kinds of guest, and kindOf names each as Proxmox Backup Server does.
const (
	typeVM        = "qemu"
	typeContainer = "lxc"
)

// backupTypeOf is a guest's kind as Proxmox Backup Server names it: vm or ct.
func backupTypeOf(guestType string) string {
	if guestType == typeContainer {
		return "ct"
	}

	return "vm"
}

// guestRef is where a guest is: its id, its kind and the node it is on, which every call about it is made to.
type guestRef struct {
	VMID int64
	Name string
	Type string
	Node string
}

// errNoGuest is a guest that is not in the cluster.
var errNoGuest = errors.New("no such guest")

// missing is the refusal of something asked for by name that is not there, so a tool making it can tell that from PVE failing to say what there is.
type missing struct{ error }

// isMissing says whether err says only that what was asked for is not there.
func isMissing(err error) bool {
	var m missing

	return errors.As(err, &m)
}

// findGuest finds a guest by its id, or by its name where that is unique, from the cluster's list of what it runs.
func findGuest(ctx context.Context, r *registry, guest string) (guestRef, error) {
	guest = strings.TrimSpace(guest)
	if guest == "" {
		return guestRef{}, errors.New("guest is required: a guest's id (100) or its name")
	}

	res, err := r.pve.GetClusterResources(ctx, pve.GetClusterResourcesOptions{Type: "vm"})
	if err != nil {
		return guestRef{}, fmt.Errorf("listing the cluster's guests: %w", err)
	}

	id, byID := strconv.ParseInt(guest, 10, 64)
	var named []guestRef
	for _, g := range res.Answer {
		ref := guestRef{VMID: g.Vmid, Name: g.Name, Type: g.Type, Node: g.Node}
		if byID == nil && g.Vmid == id {
			return ref, nil
		}
		if strings.EqualFold(g.Name, guest) {
			named = append(named, ref)
		}
	}

	switch len(named) {
	case 0:
		return guestRef{}, fmt.Errorf("%w: no guest in the cluster has the id or name %q", errNoGuest, guest)
	case 1:
		return named[0], nil
	default:
		ids := make([]string, 0, len(named))
		for _, g := range named {
			ids = append(ids, strconv.FormatInt(g.VMID, 10))
		}

		return guestRef{}, fmt.Errorf("%d guests are named %q (%s): name one by its id", len(named), guest, strings.Join(ids, ", "))
	}
}

// tags are a guest's tags as PVE writes them, separated by semicolons, sorted.
func tags(s string) []string {
	out := []string{}
	for t := range strings.FieldsFuncSeq(s, func(r rune) bool { return r == ';' || r == ',' || r == ' ' }) {
		out = append(out, t)
	}
	slices.Sort(out)

	return slices.Compact(out)
}

// percent is part of a whole in per cent, rounded to one place: 0 when there is no whole.
func percent(part, whole int64) float64 {
	if whole <= 0 {
		return 0
	}

	return float64(int64(float64(part)*1000/float64(whole))) / 10
}

// sortedBy sorts rows by a key, then by a second one.
func sortedBy[T any, K cmp.Ordered](rows []T, key func(T) K) {
	slices.SortStableFunc(rows, func(a, b T) int { return cmp.Compare(key(a), key(b)) })
}

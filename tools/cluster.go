package tools

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/katbyte/go-kt/httpc"
	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// rootUser is who PVE lets make a cluster, add a node to one and remove one.
const rootUser = "root@pam"

// errNoRoot is a tool that needs root's password, which the server was not given.
var errNoRoot = errors.New("PVE lets only root do this, signed in with a password, and takes no API token for it, root's own included: start pve-mcp with --root-password-file (PVE_ROOT_PASSWORD_FILE) naming a file that holds root's password")

// clusterName is what PVE takes as a cluster's name: letters, digits and dashes inside, 15 at most.
var clusterName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,13}[A-Za-z0-9])?$`)

// rootAt signs in as root at an address, trusting its certificate as trust says. It is not logged: what is sent holds root's password.
func (r *registry) rootAt(ctx context.Context, address string, trust client.Option) (*pve.Client, error) {
	if r.root == nil {
		return nil, errNoRoot
	}

	c, err := pve.Login(ctx, address, rootUser, r.root.Password, trust)
	if err != nil {
		return nil, fmt.Errorf("signing in as root at %s: %w", address, err)
	}

	return c, nil
}

// rootHere signs in as root at the node the tools were given.
func (r *registry) rootHere(ctx context.Context) (*pve.Client, error) {
	if r.root == nil {
		return nil, errNoRoot
	}

	return r.rootAt(ctx, r.root.Server, client.WithTLS(r.root.Trust))
}

// clusterNode is one node as the cluster knows it.
type clusterNode struct {
	Name        string `json:"name"`
	ID          int64  `json:"id,omitempty"          jsonschema:"its number in the cluster"`
	Online      bool   `json:"online"`
	Asked       bool   `json:"asked,omitempty"       jsonschema:"the node this MCP server asks, which answers for the rest"`
	Address     string `json:"address,omitempty"     jsonschema:"the address the other nodes reach it at"`
	Votes       int64  `json:"votes,omitempty"       jsonschema:"its votes towards the cluster being quorate"`
	Fingerprint string `json:"fingerprint,omitempty" jsonschema:"the SHA-256 fingerprint of its certificate"`
}

// clusterState is the cluster as it is: its name, whether it is quorate and its nodes. A node on its own has no name, and is its only node.
type clusterState struct {
	Cluster string        `json:"cluster,omitempty"  jsonschema:"the cluster's name; none for a node on its own"`
	Quorate bool          `json:"quorate"            jsonschema:"whether enough nodes are up for the cluster to change anything; a node on its own always is"`
	JoinsBy string        `json:"joins_by,omitempty" jsonschema:"the node a node being added is joined to the cluster by"`
	Nodes   []clusterNode `json:"nodes"`
}

// asked is the node the tools were given.
func (s clusterState) asked() clusterNode {
	for _, n := range s.Nodes {
		if n.Asked {
			return n
		}
	}

	return clusterNode{}
}

// member is a node of the cluster by name.
func (s clusterState) member(name string) (clusterNode, bool) {
	for _, n := range s.Nodes {
		if n.Name == name {
			return n, true
		}
	}

	return clusterNode{}, false
}

// names are the cluster's nodes' names.
func (s clusterState) names() string {
	names := make([]string, 0, len(s.Nodes))
	for _, n := range s.Nodes {
		names = append(names, n.Name)
	}

	return strings.Join(names, ", ")
}

// clusterOf reads the cluster from a client: its status, and for a cluster the address, votes and fingerprint of each node.
func clusterOf(ctx context.Context, c *pve.Client) (clusterState, error) {
	status, err := c.GetClusterStatus(ctx)
	if err != nil {
		return clusterState{}, fmt.Errorf("reading the cluster's status: %w", err)
	}

	out := clusterState{Quorate: true, Nodes: []clusterNode{}}
	for _, s := range status.Answer {
		switch s.Type {
		case "cluster":
			out.Cluster, out.Quorate = s.Name, bool(s.Quorate)
		case "node":
			out.Nodes = append(out.Nodes, clusterNode{Name: s.Name, ID: s.Nodeid, Online: bool(s.Online), Asked: bool(s.Local), Address: s.Ip})
		}
	}
	if out.Cluster == "" {
		return out, nil
	}

	// how to join is what the cluster says of each node's address, votes and certificate
	join, err := c.GetClusterConfigJoin(ctx)
	if err != nil {
		return out, fmt.Errorf("reading how a node joins the cluster %s: %w", out.Cluster, err)
	}
	out.JoinsBy = join.PreferredNode
	for i, n := range out.Nodes {
		at := slices.IndexFunc(join.Nodelist, func(j pve.GetClusterConfigJoinAnswerNodelist) bool { return j.Name == n.Name })
		if at < 0 {
			continue
		}
		j := join.Nodelist[at]
		out.Nodes[i].Votes, out.Nodes[i].Fingerprint = int64(j.QuorumVotes), j.PveFp
		if j.PveAddr != "" {
			out.Nodes[i].Address = j.PveAddr
		}
	}
	sortedBy(out.Nodes, func(n clusterNode) string { return n.Name })

	return out, nil
}

// clusterGetOut is the cluster, and what a caller should know of it.
type clusterGetOut struct {
	clusterState
	Corosync *corosyncRow `json:"corosync,omitempty" jsonschema:"how the nodes talk to each other, for a cluster"`
	Note     string       `json:"note,omitempty"     jsonschema:"what a caller should know, such as that the node is in no cluster"`
}

// corosyncRow is how a cluster's nodes talk to each other, and the outside vote a cluster of two may have.
type corosyncRow struct {
	Version   string            `json:"config_version,omitempty" jsonschema:"how many times its settings have been changed"`
	LinkMode  string            `json:"link_mode,omitempty"      jsonschema:"how it uses more than one link: passive talks over one at a time"`
	IPVersion string            `json:"ip_version,omitempty"`
	SecAuth   string            `json:"secauth,omitempty"        jsonschema:"whether what the nodes say to each other is signed and encrypted"`
	Links     []string          `json:"links"                    jsonschema:"the numbers of the links it talks over, which cluster_join's links fill"`
	QDevice   map[string]string `json:"qdevice,omitempty"        jsonschema:"the outside vote a cluster of two may have, and how it is; none when there is none"`
}

// clusterChangeOut is what making a cluster answers: what was done, the task that did it, and the cluster after.
type clusterChangeOut struct {
	changed
	Task *taskRow `json:"task,omitempty" jsonschema:"the task that makes the change, which task_get and task_log follow; none when nothing was done"`
	clusterState
}

// clusterJoinOut is what adding a node answers: the node, beside what making a cluster answers.
type clusterJoinOut struct {
	clusterChangeOut
	Node string `json:"node" jsonschema:"the name of the node added"`
}

// clusterNodeRemoveOut is what removing a node answers: what would go, or went, and the nodes after.
type clusterNodeRemoveOut struct {
	Node string `json:"node"`
	removal
	Nodes []clusterNode `json:"nodes" jsonschema:"the cluster's nodes after"`
}

// maxLinks is how many networks PVE lets a cluster talk over: link0 to link7.
const maxLinks = 8

func registerClusterTools(r *registry) {
	add(r, readTool, &mcp.Tool{
		Name:        "cluster_get",
		Description: "Describe the cluster: its name, whether it is quorate, and each node with its id, whether it is online, its address, its votes and its certificate's fingerprint. A node on its own is said to be, with what cluster_create does.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, clusterGetOut, error) {
		var out clusterGetOut
		state, err := clusterOf(ctx, r.pve)
		out.clusterState = state
		if err != nil {
			return nil, out, err
		}

		switch {
		case out.Cluster == "":
			out.Note = out.asked().Name + " is on its own, in no cluster: cluster_create makes one of it, which cluster_join then adds nodes to"

			return nil, out, nil
		case !out.Quorate:
			out.Note = "the cluster is not quorate: too few of its nodes are up, and nothing can be started, stopped or changed until more are"
		}

		out.Corosync, err = corosyncOf(ctx, r)

		return nil, out, err
	})

	type clusterCreateIn struct {
		Name   string   `json:"name"              jsonschema:"the cluster's name: letters, digits and dashes, 15 at most; it cannot be changed after"`
		Links  []string `json:"links,omitempty"   jsonschema:"this node's address on each network the cluster talks over, link0 first, at most 8; its own address unless given"`
		Wait   int      `json:"wait,omitempty"    jsonschema:"seconds to wait for it to finish, at most 600; 60 unless given, and 0 is the 60"`
		DryRun bool     `json:"dry_run,omitempty" jsonschema:"say what would be done and do nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "cluster_create",
		Description: "Make a cluster of the node this MCP server asks, which must be on its own; cluster_join then adds other nodes to it. A node is in one cluster only, and the name cannot be changed after. It needs root's password (--root-password-file): PVE takes no API token for it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in clusterCreateIn) (*mcp.CallToolResult, clusterChangeOut, error) {
		out := clusterChangeOut{Changes: []string{}, DryRun: in.DryRun}
		name := strings.TrimSpace(in.Name)
		if !clusterName.MatchString(name) {
			return nil, out, fmt.Errorf("%q is not a name PVE takes for a cluster: letters, digits and dashes, starting and ending with a letter or digit, 15 at most", in.Name)
		}
		links, err := linksOf(in.Links)
		if err != nil {
			return nil, out, err
		}

		state, err := clusterOf(ctx, r.pve)
		out.clusterState = state
		if err != nil {
			return nil, out, err
		}
		here := out.asked()
		at := cmp.Or(links[0], here.Address)
		switch {
		case out.Cluster == name:
			out.noted("nothing needed doing: %s is already in the cluster %s", here.Name, name)

			return nil, out, nil
		case out.Cluster != "":
			return nil, out, fmt.Errorf("%s is already in the cluster %s, and a node is in one cluster only", here.Name, out.Cluster)
		}

		if in.DryRun {
			out.did("would make the cluster %s of %s, at %s", "", name, here.Name, at)

			return nil, out, nil
		}
		root, err := r.rootHere(ctx)
		if err != nil {
			return nil, out, err
		}
		res, err := root.PostClusterConfig(ctx, pve.PostClusterConfigRequest{Clustername: name, LinkN: links})
		if err != nil {
			return nil, out, fmt.Errorf("making the cluster %s: %w", name, err)
		}
		if res.Answer == nil || *res.Answer == "" {
			return nil, out, errors.New("making the cluster: the PVE did not say which task it started")
		}
		out.did("", "made the cluster %s of %s, at %s", name, here.Name, at)

		// making a cluster restarts what holds the node's logins, which refuses every one for a moment
		row, err := restartingTask(ctx, root, *res.Answer, mcpregistry.WaitFor(min(in.Wait, 600), time.Minute))
		out.Task = &row
		if err != nil {
			return nil, out, err
		}
		if row.Status == "running" {
			out.noted("the task was still running when the wait was over: task_get follows it")

			return nil, out, nil
		}

		// the cluster's own status shows it a moment after the task that made it ends
		if out.clusterState, err = waitCluster(ctx, r.pve, name, time.Minute); err != nil {
			return nil, out, err
		}
		switch {
		case out.Cluster != name:
			out.noted("the cluster did not show in PVE's status yet when the wait was over: cluster_get follows it")
		case !out.Quorate:
			out.noted("the cluster is made and not quorate yet, and cluster_join takes no node until it is: cluster_get follows it")
		}

		return nil, out, nil
	})

	type clusterJoinIn struct {
		Address     string   `json:"address"           jsonschema:"the node to add, as this MCP server reaches it: a name or an IP address, or https://host:port"`
		Fingerprint string   `json:"fingerprint"       jsonschema:"the SHA-256 fingerprint of that node's certificate, from its dashboard under System, Certificates, which it is trusted by"`
		Links       []string `json:"links,omitempty"   jsonschema:"the node's address on each network the cluster talks over, link0 first, as many as the cluster has; its own address unless given"`
		Wait        int      `json:"wait,omitempty"    jsonschema:"seconds to wait for it to be online in the cluster, at most 600; 120 unless given, and 0 is the 120"`
		DryRun      bool     `json:"dry_run,omitempty" jsonschema:"say what would be done and do nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "cluster_join",
		Description: "Add a node that is on its own, with no guests, to the cluster: the node is asked to join by way of the node this MCP server asks. It needs root's password (--root-password-file), which the node to add must have too. Once added, the node's certificate is one the cluster signed, with a new fingerprint.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in clusterJoinIn) (*mcp.CallToolResult, clusterJoinOut, error) {
		var out clusterJoinOut
		out.Changes, out.DryRun = []string{}, in.DryRun
		if r.root == nil {
			return nil, out, errNoRoot
		}
		links, err := linksOf(in.Links)
		if err != nil {
			return nil, out, err
		}

		state, err := clusterOf(ctx, r.pve)
		out.clusterState = state
		if err != nil {
			return nil, out, err
		}
		if out.Cluster == "" {
			return nil, out, fmt.Errorf("%s is in no cluster: cluster_create makes one of it first", out.asked().Name)
		}
		by, ok := out.member(out.JoinsBy)
		if !ok || by.Address == "" || by.Fingerprint == "" {
			by = out.asked()
		}

		trust, err := httpc.Certificate{Fingerprint: in.Fingerprint}.TLS()
		if err != nil {
			return nil, out, fmt.Errorf("the node to add's fingerprint: %w", err)
		}
		// a node that has joined shows the certificate the cluster signed it, which the cluster lists, though its API may show the old one a while
		for _, n := range out.Nodes {
			if n.Fingerprint != "" && strings.EqualFold(n.Fingerprint, strings.TrimSpace(in.Fingerprint)) {
				out.Node = n.Name
				out.noted("nothing needed doing: %s is already in the cluster %s", n.Name, out.Cluster)

				return nil, out, nil
			}
		}
		joining, err := r.rootAt(ctx, in.Address, client.WithTLS(trust))
		if err != nil {
			return nil, out, err
		}
		theirs, err := clusterOf(ctx, joining)
		if err != nil {
			return nil, out, fmt.Errorf("asking the node at %s: %w", in.Address, err)
		}
		out.Node = theirs.asked().Name
		switch {
		case theirs.Cluster == out.Cluster:
			out.noted("nothing needed doing: %s is already in the cluster %s", out.Node, out.Cluster)

			return nil, out, nil
		case theirs.Cluster != "":
			return nil, out, fmt.Errorf("the node at %s, %s, is in the cluster %s already, and a node is in one cluster only", in.Address, out.Node, theirs.Cluster)
		}
		if _, clash := out.member(out.Node); clash {
			return nil, out, fmt.Errorf("the cluster %s has a node named %s already: the node at %s needs another name", out.Cluster, out.Node, in.Address)
		}
		if !out.Quorate {
			return nil, out, fmt.Errorf("the cluster %s is not quorate, and PVE adds no node to it until it is: one just made takes a moment, and cluster_get says when it is", out.Cluster)
		}
		if err := noGuests(ctx, joining, out.Node); err != nil {
			return nil, out, err
		}

		if in.DryRun {
			out.did("would add %s to the cluster %s, by way of %s at %s", "", out.Node, out.Cluster, by.Name, by.Address)

			return nil, out, nil
		}
		res, err := joining.PostClusterConfigJoin(ctx, pve.PostClusterConfigJoinRequest{Hostname: by.Address, Fingerprint: by.Fingerprint, Password: r.root.Password, LinkN: links})
		if err != nil {
			return nil, out, fmt.Errorf("asking %s to join the cluster %s: %w", out.Node, out.Cluster, err)
		}
		out.did("", "added %s to the cluster %s, by way of %s at %s", out.Node, out.Cluster, by.Name, by.Address)

		// a node joining restarts what serves its API, so it is followed from the cluster, and its task once it answers again
		wait := mcpregistry.WaitFor(min(in.Wait, 600), 2*time.Minute)
		deadline := time.Now().Add(wait)
		online, err := waitOnline(ctx, r.pve, joining, out.Node, res.Answer, wait)
		switch {
		case err != nil:
			return nil, out, err
		case !online:
			out.noted("%s was not online in the cluster yet when the wait was over: cluster_get follows it", out.Node)
		case res.Answer != nil:
			row, terr := restartingTask(ctx, r.pve, *res.Answer, max(time.Until(deadline), time.Minute))
			if terr != nil {
				out.noted("%s is online in the cluster, and its task could not be read yet: %v", out.Node, terr)
			} else {
				out.Task = &row
			}
		}
		if out.clusterState, err = clusterOf(ctx, r.pve); err != nil {
			return nil, out, err
		}
		if n, ok := out.member(out.Node); ok && n.Fingerprint != "" && !strings.EqualFold(n.Fingerprint, strings.TrimSpace(in.Fingerprint)) {
			// the node takes up the certificate the cluster signed when what serves its API restarts, a while after it has joined
			if shows(ctx, in.Address, n.Fingerprint, time.Until(deadline)) {
				out.noted("%s's certificate is now one the cluster signed: its fingerprint is %s", out.Node, n.Fingerprint)
			} else {
				out.noted("%s's certificate is to be one the cluster signed, with the fingerprint %s, and it still shows its old one: it takes up the new one when its API restarts", out.Node, n.Fingerprint)
			}
		}

		return nil, out, nil
	})

	type clusterNodeRemoveIn struct {
		Node    string `json:"node"              jsonschema:"the node to remove from the cluster, which must be switched off"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it; without this nothing is removed, and the answer says what would go"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "cluster_node_remove",
		Description: "Remove a node from the cluster for good. It must be switched off, and must never start again with the disk it has, as it would still take itself for part of the cluster: reinstall it to use it again. PVE removes nothing from a cluster that is not quorate, as one of two nodes is once the other is off; the answer then says the command that lets it go on. Without confirm it only says what would go. It needs root's password (--root-password-file).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in clusterNodeRemoveIn) (*mcp.CallToolResult, clusterNodeRemoveOut, error) {
		out := clusterNodeRemoveOut{Node: strings.TrimSpace(in.Node)}

		state, err := clusterOf(ctx, r.pve)
		out.Nodes = state.Nodes
		if err != nil {
			return nil, out, err
		}
		n, ok := state.member(out.Node)
		switch {
		case state.Cluster == "":
			return nil, out, fmt.Errorf("%s is in no cluster, so it has no node to remove", state.asked().Name)
		case !ok:
			return nil, out, fmt.Errorf("the cluster %s has no node %q: it has %s", state.Cluster, out.Node, state.names())
		case n.Asked:
			return nil, out, fmt.Errorf("%s is the node this MCP server asks: remove it by way of another node of the cluster", n.Name)
		case n.Online:
			return nil, out, fmt.Errorf("%s is online: switch it off first, and do not start it again with the disk it has", n.Name)
		}

		out.goes("%s from the cluster %s, with its vote: it cannot come back without being reinstalled", n.Name, state.Cluster)
		guests, err := r.pve.GetClusterResources(ctx, pve.GetClusterResourcesOptions{Type: "vm"})
		if err != nil {
			return nil, out, fmt.Errorf("listing the cluster's guests: %w", err)
		}
		for _, g := range guests.Answer {
			if g.Node == n.Name {
				out.goes("guest %s, set up on %s alone, which cannot be started until its setup is moved to another node by hand", guestRef{VMID: g.Vmid, Name: g.Name}.named(), n.Name)
			}
		}
		// a cluster that has lost quorum, as one of two nodes does when the other is off, has PVE remove nothing, and its API cannot lower the votes
		// the cluster needs: that is done on a node that is up
		if !state.Quorate {
			why := fmt.Sprintf("the cluster %s is not quorate with %s off, and PVE removes no node until it is: on a node that is up, `pvecm expected %d` lets the cluster go on with the votes it has, then ask again", state.Cluster, n.Name, state.votesUp())
			if !in.Confirm {
				out.Note = "nothing was removed: " + why

				return nil, out, nil
			}

			return nil, out, errors.New(why)
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}

		root, err := r.rootHere(ctx)
		if err != nil {
			return nil, out, err
		}
		if _, err := root.DeleteClusterConfigNodesByNode(ctx, n.Name); err != nil {
			return nil, out, fmt.Errorf("removing %s from the cluster: %w", n.Name, err)
		}
		out.done()

		if state, err = clusterOf(ctx, r.pve); err != nil {
			return nil, out, err
		}
		out.Nodes = state.Nodes

		return nil, out, nil
	})
}

// noGuests refuses a node with guests of its own, which PVE does not add to a cluster: their ids could be the cluster's guests' too.
func noGuests(ctx context.Context, c *pve.Client, node string) error {
	guests, err := c.GetClusterResources(ctx, pve.GetClusterResourcesOptions{Type: "vm"})
	if err != nil {
		return fmt.Errorf("listing %s's guests: %w", node, err)
	}
	if len(guests.Answer) == 0 {
		return nil
	}

	names := make([]string, 0, len(guests.Answer))
	for _, g := range guests.Answer {
		names = append(names, guestRef{VMID: g.Vmid, Name: g.Name}.named())
	}

	return fmt.Errorf("%s has guests (%s): PVE adds only a node with none, as their ids could be the cluster's guests' too; back them up and remove them first", node, strings.Join(names, ", "))
}

// votesUp is how many votes the nodes that are online have, counting a node whose votes are not known as one.
func (s clusterState) votesUp() int64 {
	up := int64(0)
	for _, n := range s.Nodes {
		if n.Online {
			up += max(n.Votes, 1)
		}
	}

	return up
}

// shows waits up to a while for the server at an address to show the certificate with a fingerprint, and says whether it did.
func shows(ctx context.Context, address, fingerprint string, wait time.Duration) bool {
	trust, err := httpc.Certificate{Fingerprint: fingerprint}.TLS()
	if err != nil {
		return false
	}
	base, err := pve.Address(address)
	if err != nil {
		return false
	}
	u, err := url.Parse(base)
	if err != nil {
		return false
	}

	deadline := time.Now().Add(wait)
	for {
		dialer := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: trust}
		if conn, err := dialer.DialContext(ctx, "tcp", u.Host); err == nil {
			_ = conn.Close()

			return true
		}
		if time.Now().After(deadline) {
			return false
		}

		select {
		case <-ctx.Done():
			return false
		case <-time.After(2 * time.Second):
		}
	}
}

// restartingTask waits up to a while for a task that restarts what serves the node's API, or what holds its logins, to end: making a cluster and
// joining one both do. A task that cannot be read then is asked again until the wait is over, and only then is the error answered.
func restartingTask(ctx context.Context, c *pve.Client, upid string, wait time.Duration) (taskRow, error) {
	deadline := time.Now().Add(wait)
	for {
		row, err := taskNowOn(ctx, c, upid)
		if (err == nil && row.Ended != "") || time.Now().After(deadline) {
			return row, err
		}

		select {
		case <-ctx.Done():
			return row, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// waitCluster waits up to a while for a node's status to show it in a quorate cluster, and answers the cluster as it is when it does or the wait is
// over.
func waitCluster(ctx context.Context, c *pve.Client, name string, wait time.Duration) (clusterState, error) {
	deadline := time.Now().Add(wait)
	for {
		// a node making a cluster restarts what holds the cluster's state, and may not answer for a moment, or be quorate
		state, err := clusterOf(ctx, c)
		if (err == nil && state.Cluster == name && state.Quorate) || time.Now().After(deadline) {
			return state, err
		}

		select {
		case <-ctx.Done():
			return state, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// waitOnline waits up to a while for a node to be in the cluster and online, and says whether it was. The node's own task is watched beside it, so a
// join that fails is answered as soon as it does, with what the node said, and not waited out.
func waitOnline(ctx context.Context, c, joining *pve.Client, node string, upid *string, wait time.Duration) (bool, error) {
	deadline := time.Now().Add(wait)
	for {
		// a cluster taking a node in may not answer for a moment, which is waited out like the node
		if state, err := clusterOf(ctx, c); err == nil {
			if n, ok := state.member(node); ok && n.Online {
				return true, nil
			}
		}
		// the node's API restarts partway with the cluster's certificate, so a task that cannot be read says nothing either way
		if upid != nil {
			if row, err := taskNowOn(ctx, joining, *upid); err == nil && row.Ended != "" && !row.OK {
				return false, fmt.Errorf("%s did not join the cluster: %s%s", node, row.Status, saidLast(ctx, joining, *upid))
			}
		}
		if time.Now().After(deadline) {
			return false, nil
		}

		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// saidLast is what a failed task said last before it ended, as ": what it said", or nothing when its log cannot be read.
func saidLast(ctx context.Context, c *pve.Client, upid string) string {
	u, err := pve.ParseUPID(upid)
	if err != nil {
		return ""
	}
	var start, limit int64 = 0, 1000
	res, err := c.GetNodesByNodeTasksByUpidLog(ctx, u.Node, u.String(), pve.GetNodesByNodeTasksByUpidLogOptions{Start: &start, Limit: &limit})
	if err != nil {
		return ""
	}

	for _, l := range slices.Backward(res.Answer) {
		if line := strings.TrimSpace(l.T); line != "" && !strings.HasPrefix(line, "TASK ") {
			return ": " + line
		}
	}

	return ""
}

// linksOf is a node's addresses on the networks a cluster talks over, by link number, as PVE takes them. None leaves PVE to use the node's own.
func linksOf(given []string) (map[int]string, error) {
	if len(given) > maxLinks {
		return nil, fmt.Errorf("a cluster talks over %d networks at most, and %d addresses were given", maxLinks, len(given))
	}

	out := make(map[int]string, len(given))
	for i, address := range given {
		if out[i] = strings.TrimSpace(address); out[i] == "" {
			return nil, fmt.Errorf("link%d's address is empty: give each network's address, link0 first", i)
		}
	}

	return out, nil
}

// corosyncOf is how a cluster's nodes talk to each other, with its outside vote when it has one.
func corosyncOf(ctx context.Context, r *registry) (*corosyncRow, error) {
	totem, err := r.pve.GetClusterConfigTotem(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading how the nodes talk to each other: %w", err)
	}
	row := &corosyncRow{Links: []string{}}
	if t := totem.Answer; t != nil {
		row.Version, row.LinkMode, row.IPVersion, row.SecAuth = t.ConfigVersion, t.LinkMode, t.IpVersion, t.Secauth
		for _, i := range t.Interface {
			row.Links = append(row.Links, i.Linknumber)
		}
		slices.Sort(row.Links)
	}

	var qdevice map[string]json.RawMessage
	if err := readCall(ctx, r.pve, "/cluster/config/qdevice", &qdevice); err != nil {
		return nil, fmt.Errorf("reading the cluster's outside vote: %w", err)
	}
	if len(qdevice) > 0 {
		row.QDevice = settingsOf(qdevice)
	}

	return row, nil
}

// Package setup takes a PVE fresh out of its installer to the one acceptance/layout describes, a step at a time, through the SDK. The live tests walk
// the same steps and read the PVE back after each, and the test environment runs them to hand a ready PVE to anything else that wants one.
//
// Every step makes sure of something and can be run again: it looks first, and makes only what is not there.
package setup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/katbyte/pandorest/client"

	"github.com/katbyte/pve-mcp/acceptance/layout"
	"github.com/katbyte/pve-mcp/sdk/pve"
)

// PVE is a PVE being set up, by a client logged in as root.
type PVE struct {
	Root *pve.Client
	// Node is the node's name, which the PVE must have
	Node string
	// Logf is told what is being done, and may be nil
	Logf func(format string, args ...any)
}

// Made is what a test needs beside root's token, for a PVE that was set up.
type Made struct {
	Version      string
	AuditorToken string
}

func (p *PVE) logf(format string, args ...any) {
	if p.Logf != nil {
		p.Logf(format, args...)
	}
}

// Disposable refuses a PVE that is not the one made to be thrown away: it must have this node, and no node the layout does not name.
func (p *PVE) Disposable(ctx context.Context) error {
	nodes, err := p.Root.GetNodes(ctx)
	if err != nil {
		return fmt.Errorf("listing the nodes: %w", err)
	}

	names := make([]string, 0, len(nodes.Answer))
	for _, n := range nodes.Answer {
		names = append(names, n.Node)
	}
	if !slices.Contains(names, p.Node) || slices.ContainsFunc(names, func(n string) bool { return !slices.Contains(layout.Nodes, n) }) {
		return fmt.Errorf("this PVE has the nodes %v, and the throwaway one has %s and at most %v: it is not the PVE made to be thrown away, and is left alone", names, p.Node, layout.Nodes)
	}

	return nil
}

// LinkMade gives the node its address on the link between the two machines, on the network card no bridge uses, and writes both nodes' addresses
// into its hosts file. A node's address is the one its name has there, so it is what a cluster made of it, or a node added to one, goes by.
func (p *PVE) LinkMade(ctx context.Context) error {
	cards, err := p.Root.GetNodesByNodeNetwork(ctx, p.Node)
	if err != nil {
		return fmt.Errorf("listing %s's network cards: %w", p.Node, err)
	}

	bridged := map[string]bool{}
	for i := range cards.Answer {
		for port := range strings.FieldsSeq(cards.Answer[i].BridgePorts) {
			bridged[port] = true
		}
	}
	var card *pve.GetNodesByNodeNetworkAnswer
	for i := range cards.Answer {
		c := &cards.Answer[i]
		if c.Type == "eth" && !bridged[c.Iface] && (card == nil || c.Iface < card.Iface) {
			card = c
		}
	}
	if card == nil {
		return fmt.Errorf("%s has no network card beside the one its bridge uses: start it as .scripts/testenv.sh does, with the link to the other node", p.Node)
	}

	want := layout.Address[p.Node] + "/" + strconv.Itoa(layout.LinkPrefix)
	if card.Cidr != want {
		p.logf("giving %s the address %s on %s", p.Node, want, card.Iface)
		if _, err := p.Root.PutNodesByNodeNetworkByIface(ctx, p.Node, card.Iface, pve.PutNodesByNodeNetworkByIfaceRequest{Type: "eth", Cidr: want, Autostart: new(client.Flag(true))}); err != nil {
			return fmt.Errorf("setting %s's address on %s: %w", p.Node, card.Iface, err)
		}
		applied, err := p.Root.PutNodesByNodeNetwork(ctx, p.Node, pve.PutNodesByNodeNetworkRequest{})
		if err != nil {
			return fmt.Errorf("applying %s's network settings: %w", p.Node, err)
		}
		if err := p.Wait(ctx, applied.Answer); err != nil {
			return fmt.Errorf("applying %s's network settings: %w", p.Node, err)
		}
	}

	return p.hostsMade(ctx)
}

// hostsMade writes each node's address on the link into the node's hosts file, in place of any line naming it already.
func (p *PVE) hostsMade(ctx context.Context) error {
	hosts, err := p.Root.GetNodesByNodeHosts(ctx, p.Node)
	if err != nil {
		return fmt.Errorf("reading %s's hosts file: %w", p.Node, err)
	}

	lines := strings.Split(strings.TrimRight(hosts.Data, "\n"), "\n")
	for _, node := range layout.Nodes {
		want := layout.Address[node] + " " + node + "." + layout.Domain + " " + node
		at := slices.IndexFunc(lines, func(l string) bool { return names(l, node) })
		switch {
		case at < 0:
			lines = append(lines, want)
		case lines[at] != want:
			lines[at] = want
		}
	}
	written := strings.Join(lines, "\n") + "\n"
	if written == hosts.Data {
		return nil
	}

	p.logf("writing the nodes' addresses into %s's hosts file", p.Node)
	if _, err := p.Root.PostNodesByNodeHosts(ctx, p.Node, pve.PostNodesByNodeHostsRequest{Data: written, Digest: hosts.Digest}); err != nil {
		return fmt.Errorf("writing %s's hosts file: %w", p.Node, err)
	}

	return nil
}

// Ready waits for the node's scheduler, which runs the backup jobs, to start. A PVE answers its API before the scheduler is up, and until it is, a backup
// job cannot be made: PVE fails to lock a file in a folder the scheduler makes.
func (p *PVE) Ready(ctx context.Context) error {
	for {
		state := ""
		res, err := p.Root.GetNodesByNodeServicesByServiceState(ctx, p.Node, "pvescheduler")
		if err == nil && res.Answer != nil {
			state = res.State
		}
		if state == "running" {
			return nil
		}

		p.logf("waiting for the scheduler on %s to start", p.Node)
		select {
		case <-ctx.Done():
			return fmt.Errorf("the scheduler on %s never started: %w (last: %q, %w)", p.Node, context.Cause(ctx), state, err)
		case <-time.After(5 * time.Second):
		}
	}
}

// Token makes an API token for a user, which may do all the user may, and answers it as PVE writes one, user@realm!name=secret. PVE shows a token's
// secret only when it is made, so one already there is made again.
func (p *PVE) Token(ctx context.Context, user, name string) (string, error) {
	users, err := p.Root.GetAccessUsers(ctx, pve.GetAccessUsersOptions{Full: new(true)})
	if err != nil {
		return "", fmt.Errorf("listing the users: %w", err)
	}
	for _, u := range users.Answer {
		if u.Userid != user {
			continue
		}
		for _, t := range u.Tokens {
			if t.Tokenid == name {
				if _, err := p.Root.DeleteAccessUsersByUseridTokenByTokenid(ctx, user, name); err != nil {
					return "", fmt.Errorf("removing the token %s!%s to make it again: %w", user, name, err)
				}
			}
		}
	}

	p.logf("making the API token %s!%s", user, name)
	res, err := p.Root.PostAccessUsersByUseridTokenByTokenid(ctx, user, name, pve.PostAccessUsersByUseridTokenByTokenidRequest{Privsep: new(client.Flag(false)), Comment: "made by pve-mcp's test environment"})
	if err != nil {
		return "", fmt.Errorf("making the token %s!%s: %w", user, name, err)
	}
	if res.Value == "" {
		return "", fmt.Errorf("making the token %s!%s: PVE did not answer its secret", user, name)
	}

	return res.FullTokenid + "=" + res.Value, nil
}

// All takes the PVE through every step the layout asks for, with the SDK: the SDK's suite reads what it made.
func (p *PVE) All(ctx context.Context) (*Made, error) {
	made, err := p.Base(ctx)
	if err != nil {
		return nil, err
	}

	for _, step := range []func(context.Context) error{p.PoolMade, p.GuestsMade, p.JobsMade, p.BackupTaken} {
		if err := step(ctx); err != nil {
			return nil, err
		}
	}

	return made, nil
}

// Base takes the PVE through what the tools do not do themselves: that it is ready, the link its nodes talk over, and the user who may only read.
// The tools' suite makes the rest through the tools.
func (p *PVE) Base(ctx context.Context) (*Made, error) {
	v, err := p.Root.GetVersion(ctx)
	if err != nil {
		return nil, fmt.Errorf("asking the version: %w", err)
	}
	p.logf("setting up Proxmox VE %s", v.Version)
	if err := p.Ready(ctx); err != nil {
		return nil, err
	}

	for _, step := range []func(context.Context) error{p.LinkMade, p.AuditorMade} {
		if err := step(ctx); err != nil {
			return nil, err
		}
	}
	token, err := p.Token(ctx, layout.Auditor, layout.AuditorToken)
	if err != nil {
		return nil, err
	}

	return &Made{Version: v.Version, AuditorToken: token}, nil
}

// names says whether a line of a hosts file gives an address to the node.
func names(line, node string) bool {
	fields := strings.Fields(line)

	return len(fields) > 1 && !strings.HasPrefix(fields[0], "#") && slices.Contains(fields[1:], node)
}

// Member says whether a node is in the cluster this PVE is in, and whether it is online.
func (p *PVE) Member(ctx context.Context, node string) (member, online bool, err error) {
	status, err := p.Root.GetClusterStatus(ctx)
	if err != nil {
		return false, false, fmt.Errorf("reading the cluster's status: %w", err)
	}
	for _, s := range status.Answer {
		if s.Type == "node" && s.Name == node {
			return true, bool(s.Online), nil
		}
	}

	return false, false, nil
}

// ClusterMade makes sure of the cluster: made on this node, with the other node added to it. other is the other node logged in as root on its own,
// used only to add it, and password is root's, which adding a node needs. Both are root's logins, as PVE takes no token for either.
func (p *PVE) ClusterMade(ctx context.Context, other *PVE, password string) error {
	status, err := p.Root.GetClusterStatus(ctx)
	if err != nil {
		return fmt.Errorf("reading the cluster's status: %w", err)
	}
	if !slices.ContainsFunc(status.Answer, func(s pve.GetClusterStatusAnswer) bool { return s.Type == "cluster" }) {
		if err := p.makeCluster(ctx); err != nil {
			return err
		}
	}
	if err := p.Quorate(ctx); err != nil {
		return err
	}

	if member, _, err := p.Member(ctx, other.Node); err != nil || member {
		return err
	}
	join, err := p.Root.GetClusterConfigJoin(ctx)
	if err != nil {
		return fmt.Errorf("reading how to join the cluster: %w", err)
	}
	at := slices.IndexFunc(join.Nodelist, func(n pve.GetClusterConfigJoinAnswerNodelist) bool { return n.Name == p.Node })
	if at < 0 {
		return fmt.Errorf("the cluster's join information does not name %s", p.Node)
	}

	p.logf("adding %s to the cluster %s", other.Node, layout.Cluster)
	joined, err := other.Root.PostClusterConfigJoin(ctx, pve.PostClusterConfigJoinRequest{Hostname: join.Nodelist[at].PveAddr, Fingerprint: join.Nodelist[at].PveFp, Password: password})
	if err != nil {
		return fmt.Errorf("adding %s to the cluster: %w", other.Node, err)
	}
	if joined.Answer == nil {
		return fmt.Errorf("adding %s to the cluster: PVE did not say which task it started", other.Node)
	}
	if err := p.joined(ctx, other, *joined.Answer); err != nil {
		return err
	}

	// the node's API restarts with the cluster's certificate partway, so its task may not be read through the cluster for a moment
	if err := p.follow(ctx, joined.Answer, 2*time.Minute); err != nil {
		return err
	}

	return p.reached(ctx, other.Node)
}

// reached waits for a node to answer by way of the cluster three times in a row. Just after it joins, its API may still be restarting with the
// cluster's certificate, and PVE answers 596 for a node it cannot reach.
func (p *PVE) reached(ctx context.Context, node string) error {
	for inRow := 0; ; {
		_, err := p.Root.GetNodesByNodeStatus(ctx, node)
		inRow++
		if err != nil {
			inRow = 0
		}
		if inRow == 3 {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not answer by way of the cluster: %w (last: %w)", node, context.Cause(ctx), err)
		case <-time.After(2 * time.Second):
		}
	}
}

// Quorate waits for the cluster to be quorate. One just made takes a moment, and refuses a node until it is.
func (p *PVE) Quorate(ctx context.Context) error {
	for {
		status, err := p.Root.GetClusterStatus(ctx)
		if err == nil && slices.ContainsFunc(status.Answer, func(s pve.GetClusterStatusAnswer) bool { return s.Type == "cluster" && bool(s.Quorate) }) {
			return nil
		}

		p.logf("waiting for the cluster %s to be quorate", layout.Cluster)
		select {
		case <-ctx.Done():
			if err != nil {
				return fmt.Errorf("the cluster %s did not become quorate: %w (last: %w)", layout.Cluster, context.Cause(ctx), err)
			}

			return fmt.Errorf("the cluster %s did not become quorate: %w", layout.Cluster, context.Cause(ctx))
		case <-time.After(2 * time.Second):
		}
	}
}

// makeCluster makes the cluster of this node.
func (p *PVE) makeCluster(ctx context.Context) error {
	p.logf("making the cluster %s on %s", layout.Cluster, p.Node)
	made, err := p.Root.PostClusterConfig(ctx, pve.PostClusterConfigRequest{Clustername: layout.Cluster})
	if err != nil {
		return fmt.Errorf("making the cluster %s: %w", layout.Cluster, err)
	}
	if err := p.Wait(ctx, made.Answer); err != nil {
		return fmt.Errorf("making the cluster %s: %w", layout.Cluster, err)
	}

	return nil
}

// joined waits for a node asked to join to be in the cluster and online. Its API restarts partway, so it is followed from the cluster, and its task
// is watched beside it, so a join that fails says why at once and is not waited out.
func (p *PVE) joined(ctx context.Context, other *PVE, upid string) error {
	for {
		member, online, err := p.Member(ctx, other.Node)
		if err == nil && member && online {
			return nil
		}
		if res, terr := other.Root.GetNodesByNodeTasksByUpidStatus(ctx, other.Node, upid); terr == nil && res.Status != "running" && res.Exitstatus != "OK" {
			return fmt.Errorf("%s did not join the cluster: %s", other.Node, res.Exitstatus)
		}

		p.logf("waiting for %s to be online in the cluster", other.Node)
		select {
		case <-ctx.Done():
			if err != nil {
				return fmt.Errorf("%s did not come online in the cluster: %w (last: %w)", other.Node, context.Cause(ctx), err)
			}

			return fmt.Errorf("%s did not come online in the cluster: %w (last: member %t, online %t)", other.Node, context.Cause(ctx), member, online)
		case <-time.After(5 * time.Second):
		}
	}
}

// PoolMade makes sure of the resource pool.
func (p *PVE) PoolMade(ctx context.Context) error {
	pools, err := p.Root.GetPools(ctx)
	if err != nil {
		return fmt.Errorf("listing the pools: %w", err)
	}
	if slices.ContainsFunc(pools.Answer, func(pool pve.GetPoolsAnswer) bool { return pool.Poolid == layout.Pool }) {
		return nil
	}

	p.logf("making the pool %s", layout.Pool)
	if _, err := p.Root.PostPools(ctx, pve.PostPoolsRequest{Poolid: layout.Pool, Comment: "guests a weekly job backs up"}); err != nil {
		return fmt.Errorf("making the pool %s: %w", layout.Pool, err)
	}

	return nil
}

// GuestsMade makes sure of the guests: web running and tagged, db stopped and in the pool, and the template.
func (p *PVE) GuestsMade(ctx context.Context) error {
	res, err := p.Root.GetClusterResources(ctx, pve.GetClusterResourcesOptions{Type: "vm"})
	if err != nil {
		return fmt.Errorf("listing the guests: %w", err)
	}
	have := map[int64]pve.GetClusterResourcesAnswer{}
	for _, g := range res.Answer {
		have[g.Vmid] = g
	}

	for _, g := range []struct {
		vmid       int64
		name, tags string
		template   bool
	}{
		{layout.WebVM, layout.WebName, layout.Tag, false},
		{layout.TemplateVM, layout.Template, "", true},
	} {
		if _, ok := have[g.vmid]; ok {
			continue
		}

		p.logf("making the virtual machine %d (%s)", g.vmid, g.name)
		// no hardware help: a PVE running emulated has none to give
		made, err := p.Root.PostNodesByNodeQemu(ctx, p.Node, pve.PostNodesByNodeQemuRequest{
			Vmid: g.vmid, Name: g.name, Memory: "64", Cores: 1, Kvm: new(client.Flag(false)), Tags: g.tags, Ostype: "l26", Description: "made by pve-mcp's test environment",
		})
		if err != nil {
			return fmt.Errorf("making the virtual machine %d: %w", g.vmid, err)
		}
		if err := p.Wait(ctx, made.Answer); err != nil {
			return fmt.Errorf("making the virtual machine %d: %w", g.vmid, err)
		}

		if g.template {
			if _, err := p.Root.PostNodesByNodeQemuByVmidTemplate(ctx, p.Node, g.vmid, pve.PostNodesByNodeQemuByVmidTemplateRequest{}); err != nil {
				return fmt.Errorf("making %d a template: %w", g.vmid, err)
			}
		}
	}

	if _, ok := have[layout.DB]; !ok {
		if err := p.containerMade(ctx); err != nil {
			return err
		}
	}

	return p.webRunning(ctx)
}

// webRunning starts web unless it runs. The list of guests is a few seconds behind, so a machine a setup just before started reads as stopped there:
// its own state is asked instead.
func (p *PVE) webRunning(ctx context.Context) error {
	now, err := p.Root.GetNodesByNodeQemuByVmidStatusCurrent(ctx, p.Node, layout.WebVM)
	if err != nil {
		return fmt.Errorf("reading the state of %d: %w", layout.WebVM, err)
	}
	if now.Answer.Status == "running" {
		return nil
	}

	p.logf("starting %d (%s)", layout.WebVM, layout.WebName)
	started, err := p.Root.PostNodesByNodeQemuByVmidStatusStart(ctx, p.Node, layout.WebVM, pve.PostNodesByNodeQemuByVmidStatusStartRequest{})
	if err != nil {
		return fmt.Errorf("starting %d: %w", layout.WebVM, err)
	}
	if err := p.Wait(ctx, started.Answer); err != nil {
		return fmt.Errorf("starting %d: %w", layout.WebVM, err)
	}

	return nil
}

// containerMade fetches the newest Alpine container template Proxmox offers, unless the node has one, and makes db from it.
func (p *PVE) containerMade(ctx context.Context) error {
	offered, err := p.Root.GetNodesByNodeAplinfo(ctx, p.Node)
	if err != nil {
		return fmt.Errorf("listing the container templates on offer: %w", err)
	}
	template := ""
	for _, t := range offered.Answer {
		if strings.HasPrefix(t.Template, layout.DBTemplate) && strings.Contains(t.Template, "_amd64.") && t.Template > template {
			template = t.Template
		}
	}
	if template == "" {
		return fmt.Errorf("no %s container template is on offer: the node may not reach download.proxmox.com", layout.DBTemplate)
	}

	held, err := p.Root.GetNodesByNodeStorageByStorageContent(ctx, p.Node, layout.TemplateFolder, pve.GetNodesByNodeStorageByStorageContentOptions{Content: "vztmpl"})
	if err != nil {
		return fmt.Errorf("listing the container templates on %s: %w", layout.TemplateFolder, err)
	}
	volid := layout.TemplateFolder + ":vztmpl/" + template
	if !slices.ContainsFunc(held.Answer, func(c pve.GetNodesByNodeStorageByStorageContentAnswer) bool { return c.Volid == volid }) {
		if err := p.templateFetched(ctx, template); err != nil {
			return err
		}
	}

	p.logf("making the container %d (%s)", layout.DB, layout.DBName)
	made, err := p.Root.PostNodesByNodeLxc(ctx, p.Node, pve.PostNodesByNodeLxcRequest{
		Vmid: layout.DB, Hostname: layout.DBName, Ostemplate: volid, Rootfs: layout.DBRootStorage + ":1", Memory: 64, Cores: 1, Pool: layout.Pool,
		Unprivileged: new(client.Flag(true)), Onboot: new(client.Flag(true)), Description: "made by pve-mcp's test environment",
	})
	if err != nil {
		return fmt.Errorf("making the container %d: %w", layout.DB, err)
	}

	return p.Wait(ctx, made.Answer)
}

// templateFetched fetches a container template from Proxmox's list onto the folder storage, and waits for it.
func (p *PVE) templateFetched(ctx context.Context, template string) error {
	p.logf("fetching the container template %s", template)
	fetched, err := p.Root.PostNodesByNodeAplinfo(ctx, p.Node, pve.PostNodesByNodeAplinfoRequest{Storage: layout.TemplateFolder, Template: template})
	if err != nil {
		return fmt.Errorf("fetching %s: %w", template, err)
	}
	if err := p.Wait(ctx, fetched.Answer); err != nil {
		return fmt.Errorf("fetching %s: %w", template, err)
	}

	return nil
}

// JobsMade makes sure of the backup jobs: the nightly one of every guest, and the pool's, disabled.
func (p *PVE) JobsMade(ctx context.Context) error {
	jobs, err := p.Root.GetClusterBackup(ctx)
	if err != nil {
		return fmt.Errorf("listing the backup jobs: %w", err)
	}

	for _, j := range []pve.PostClusterBackupRequest{
		{Id: layout.Nightly, Schedule: layout.NightlySchedule, Storage: layout.BackupStorage, All: new(client.Flag(true)), Mode: "snapshot", Compress: "zstd", PruneBackups: layout.BackupKeep, Enabled: new(client.Flag(true)), Comment: "every guest, every night"},
		{Id: layout.PoolJob, Schedule: layout.PoolSchedule, Storage: layout.BackupStorage, Pool: layout.Pool, Mode: "stop", Compress: "zstd", Enabled: new(client.Flag(false)), Comment: "the lab's guests, weekly"},
	} {
		if slices.ContainsFunc(jobs.Answer, func(have pve.GetClusterBackupAnswer) bool { return have.Id == j.Id }) {
			continue
		}

		p.logf("making the backup job %s", j.Id)
		if _, err := p.Root.PostClusterBackup(ctx, j); err != nil {
			return fmt.Errorf("making the backup job %s: %w", j.Id, err)
		}
	}

	return nil
}

// AuditorMade makes sure of the user who may read everything and change nothing.
func (p *PVE) AuditorMade(ctx context.Context) error {
	users, err := p.Root.GetAccessUsers(ctx)
	if err != nil {
		return fmt.Errorf("listing the users: %w", err)
	}
	if !slices.ContainsFunc(users.Answer, func(u pve.GetAccessUsersAnswer) bool { return u.Userid == layout.Auditor }) {
		p.logf("making the user %s", layout.Auditor)
		if _, err := p.Root.PostAccessUsers(ctx, pve.PostAccessUsersRequest{Userid: layout.Auditor, Comment: "reads everything, changes nothing"}); err != nil {
			return fmt.Errorf("making the user %s: %w", layout.Auditor, err)
		}
	}

	if _, err := p.Root.PutAccessAcl(ctx, pve.PutAccessAclRequest{Path: "/", Roles: "PVEAuditor", Users: layout.Auditor, Propagate: new(client.Flag(true))}); err != nil {
		return fmt.Errorf("letting %s read everything: %w", layout.Auditor, err)
	}

	return nil
}

// BackupTaken makes sure web has a backup on the backup storage.
func (p *PVE) BackupTaken(ctx context.Context) error {
	vmid := int64(layout.WebVM)
	have, err := p.Root.GetNodesByNodeStorageByStorageContent(ctx, p.Node, layout.BackupStorage, pve.GetNodesByNodeStorageByStorageContentOptions{Content: "backup", Vmid: &vmid})
	if err != nil {
		return fmt.Errorf("listing the backups of %d: %w", vmid, err)
	}
	if len(have.Answer) > 0 {
		return nil
	}

	p.logf("backing up %d (%s)", layout.WebVM, layout.WebName)
	res, err := p.Root.PostNodesByNodeVzdump(ctx, p.Node, pve.PostNodesByNodeVzdumpRequest{Vmid: strconv.FormatInt(vmid, 10), Storage: layout.BackupStorage, Mode: "snapshot", Compress: "zstd", NotesTemplate: "{{guestname}}, by the test environment"})
	if err != nil {
		return fmt.Errorf("backing up %d: %w", vmid, err)
	}

	return p.Wait(ctx, res.Answer)
}

// Wait waits for a task to end, and is its failure when it did not end OK.
func (p *PVE) Wait(ctx context.Context, upid *string) error {
	return p.follow(ctx, upid, 0)
}

// follow waits for a task to end, asking again for up to patience when it cannot be read, as on a node whose API restarts partway.
func (p *PVE) follow(ctx context.Context, upid *string, patience time.Duration) error {
	if upid == nil {
		return errors.New("PVE did not say which task it started")
	}
	u, err := pve.ParseUPID(*upid)
	if err != nil {
		return err
	}

	var failing time.Time
	for {
		res, err := p.Root.GetNodesByNodeTasksByUpidStatus(ctx, u.Node, *upid)
		switch {
		case err == nil && res.Status != "running":
			if res.Exitstatus != "OK" {
				return fmt.Errorf("task %s ended: %s", *upid, res.Exitstatus)
			}

			return nil
		case err == nil:
			failing = time.Time{}
		case failing.IsZero():
			failing = time.Now()
		}
		if err != nil && time.Since(failing) >= patience {
			return fmt.Errorf("following task %s: %w", *upid, err)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("task %s did not end in time: %w", *upid, context.Cause(ctx))
		case <-time.After(2 * time.Second):
		}
	}
}

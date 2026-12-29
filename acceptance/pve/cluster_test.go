//go:build acceptance

package pve_test

import (
	"testing"

	"github.com/katbyte/go-kt/httpc"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/acceptance/layout"
	"github.com/katbyte/pve-mcp/acceptance/setup"
	"github.com/katbyte/pve-mcp/sdk/pve"
)

// rootOf is root's login at an address, trusting the certificate with a fingerprint.
func rootOf(t *testing.T, server, fingerprint string) *pve.Client {
	t.Helper()

	trust, err := httpc.Certificate{Fingerprint: fingerprint}.TLS()
	if err != nil {
		t.Fatal(err)
	}
	c, err := pve.Login(t.Context(), server, layout.Root, live.password, client.WithTLS(trust))
	if err != nil {
		t.Fatal(err)
	}

	return c
}

// The two nodes are made a cluster as root, as PVE takes no token for it, and what is read of a cluster then fits its records: its status, how a node
// joins it, its nodes, and whether a guest may move to the other node. The tools' suite makes the cluster through the tools; here it is made
// through setup, and left made, which a later run finds and checks.
//
//nolint:paralleltest // the cluster is made before what is read of it is checked
func TestTheClustersAnswersFitTheirRecords(t *testing.T) {
	p := &setup.PVE{Root: rootOf(t, live.server, live.fingerprint), Node: layout.Node, Logf: t.Logf}
	other := &setup.PVE{Node: layout.Second, Logf: t.Logf}
	// once added, the other node's certificate is one the cluster signed, and it is reached by way of the cluster
	if member, _, err := p.Member(t.Context(), layout.Second); err != nil {
		t.Fatal(err)
	} else if !member {
		other.Root = rootOf(t, live.second, live.secondPrint)
	}
	if err := p.ClusterMade(t.Context(), other, live.password); err != nil {
		t.Fatal(err)
	}

	ct, vm := "/nodes/"+layout.Node+"/lxc/101", "/nodes/"+layout.Node+"/qemu/100"
	for _, c := range []struct {
		path   string
		record any
	}{
		{"/cluster/status", []pve.GetClusterStatusAnswer{}},
		{"/cluster/config/join", pve.GetClusterConfigJoinAnswer{}},
		{"/cluster/config/nodes", []pve.GetClusterConfigNodesAnswer{}},
		{"/nodes", []pve.GetNodesAnswer{}},
		{"/nodes/" + layout.Second + "/status", pve.GetNodesByNodeStatusAnswer{}},
		{ct + "/migrate?target=" + layout.Second, pve.GetNodesByNodeLxcByVmidMigrateAnswer{}},
		{vm + "/migrate?target=" + layout.Second, pve.GetNodesByNodeQemuByVmidMigrateAnswer{}},
	} {
		t.Run(c.path, func(t *testing.T) {
			fits(t, c.path, c.record)
		})
	}

	join, err := live.c.GetClusterConfigJoin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if join.PreferredNode == "" || len(join.Nodelist) != 2 {
		t.Errorf("how to join the cluster = %+v", join.Answer)
	}
	for _, n := range join.Nodelist {
		if n.PveAddr != layout.Address[n.Name] || n.PveFp == "" || n.QuorumVotes != 1 {
			t.Errorf("%s is in the cluster as %+v, want it at %s with a fingerprint and a vote", n.Name, n, layout.Address[n.Name])
		}
	}
}

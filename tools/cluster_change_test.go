package tools

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/httpc"
	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// rootPassword is the made-up root password the cluster tools are given in these tests.
const rootPassword = "a-throwaway-root-password"

// joinInfo is how a node joins the made-up cluster: by way of pve1, with each node's address and certificate.
const joinInfo = `{"preferred_node":"pve1","config_digest":"c1","totem":{"cluster_name":"lab"},"nodelist":[
	{"name":"pve1","nodeid":1,"pve_addr":"192.0.2.11","pve_fp":"11:11","quorum_votes":1,"ring0_addr":"192.0.2.11"},
	{"name":"pve2","nodeid":2,"pve_addr":"192.0.2.12","pve_fp":"22:22","quorum_votes":1,"ring0_addr":"192.0.2.12"}]}`

// alone is the status of a node on its own, in no cluster.
func alone(name, address string) string {
	return `[{"type":"node","id":"node/` + name + `","name":"` + name + `","nodeid":0,"online":1,"local":1,"ip":"` + address + `"}]`
}

// loginAnswered has a canned PVE take root's password, as a real one does.
func loginAnswered(p *pvetest.Server) {
	p.Answer("POST /access/ticket", `{"username":"root@pam","ticket":"`+pvetest.Ticket+`","CSRFPreventionToken":"`+pvetest.CSRF+`"}`)
}

// asRoot is the options that register every tool, with root's password for a canned PVE.
func asRoot(t *testing.T, p *pvetest.Server) Options {
	t.Helper()

	trust, err := httpc.Certificate{Fingerprint: p.Fingerprint()}.TLS()
	if err != nil {
		t.Fatal(err)
	}
	opts := everything
	opts.Root = &Root{Password: rootPassword, Server: p.URL, Trust: trust}

	return opts
}

// The cluster is described node by node, with what a node joining it needs: each one's address and certificate, and the node it joins by.
func TestTheClusterIsDescribedNodeByNode(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/config/join", joinInfo)
	got := session(t, p, Options{}).Call(t, "cluster_get", nil)

	nodes := acctest.Rows(t, got["nodes"], "nodes")
	if got["cluster"] != "lab" || !acctest.BoolOf(got["quorate"]) || got["joins_by"] != "pve1" || len(nodes) != 2 || got["note"] != nil {
		t.Fatalf("the cluster = %v", got)
	}
	if n := nodes[0]; n["name"] != "pve1" || !acctest.BoolOf(n["asked"]) || !acctest.BoolOf(n["online"]) || n["address"] != "192.0.2.11" || n["fingerprint"] != "11:11" || acctest.NumOr0(n["votes"]) != 1 {
		t.Errorf("pve1 = %v", n)
	}
	if n := nodes[1]; n["name"] != "pve2" || n["asked"] != nil || !acctest.IsBool(n["online"], false) || acctest.NumOr0(n["id"]) != 2 {
		t.Errorf("pve2 = %v", n)
	}
	if corosync := acctest.Object(t, got["corosync"], "corosync"); corosync["link_mode"] != "passive" || !slices.Equal(acctest.Strs(t, corosync["links"], "links"), []string{"0", "1"}) || corosync["qdevice"] != nil {
		t.Errorf("corosync = %v", corosync)
	}

	// a cluster of two with an outside vote says how that vote is
	p.Answer("GET /cluster/config/qdevice", `{"State":"Connected","Algorithm":"Fifty-Fifty split","QNetd host":"192.0.2.50:5403"}`)
	if qdevice := acctest.Object(t, acctest.Object(t, session(t, p, Options{}).Call(t, "cluster_get", nil)["corosync"], "corosync")["qdevice"], "qdevice"); qdevice["State"] != "Connected" {
		t.Errorf("the outside vote = %v", qdevice)
	}
}

// A node on its own is said to be, with what makes a cluster of it, and is not asked how to join a cluster it is not in, which PVE refuses.
func TestANodeOnItsOwnIsSaidToBe(t *testing.T) {
	t.Parallel()

	p := pvetest.New(t)
	p.Answer("GET /cluster/status", alone("pve1", "192.0.2.11"))
	got := session(t, p, Options{}).Call(t, "cluster_get", nil)

	if got["cluster"] != nil || len(acctest.Rows(t, got["nodes"], "nodes")) != 1 || !strings.Contains(acctest.Str(got["note"]), "cluster_create") || len(p.Requests("GET /cluster/config/join")) != 0 {
		t.Errorf("a node on its own = %v", got)
	}
}

// A cluster is made as root, signed in with the password, as PVE takes no token for it; without the password the tool says how to give it. Making
// it restarts what holds the node's logins, so the task is refused a moment before it is read.
func TestAClusterIsMadeAsRoot(t *testing.T) {
	t.Parallel()

	p := pvetest.New(t)
	loginAnswered(p)
	p.Answer("GET /cluster/status", alone("pve1", "192.0.2.11"))
	upid := pvetest.UPID("pve1", "clustercreate", "lab", "root@pam", ago(time.Second))
	p.Answer("POST /cluster/config", `"`+upid+`"`)
	status, asked := "GET /nodes/pve1/tasks/"+upid+"/status", 0
	p.Fail(status, http.StatusUnauthorized, "authentication failure")
	p.Then(status, func(pvetest.Request) {
		asked++
		if asked > 1 {
			p.Answer(status, `{"status":"stopped","exitstatus":"OK","upid":"`+upid+`"}`)
		}
	})
	p.Answer("GET /nodes/pve1/tasks", `[]`)
	p.Then("POST /cluster/config", func(pvetest.Request) {
		p.Answer("GET /cluster/status", `[{"type":"cluster","name":"lab","nodes":1,"quorate":1},{"type":"node","name":"pve1","nodeid":1,"online":1,"local":1,"ip":"192.0.2.11"}]`)
		p.Answer("GET /cluster/config/join", `{"preferred_node":"pve1","nodelist":[{"name":"pve1","nodeid":1,"pve_addr":"192.0.2.11","pve_fp":"11:11","quorum_votes":1}]}`)
	})

	if msg := session(t, p, everything).CallErr(t, "cluster_create", map[string]any{"name": "lab"}); !strings.Contains(msg, "--root-password-file") {
		t.Errorf("without root's password = %q", msg)
	}
	s := session(t, p, asRoot(t, p))
	if dry := s.Call(t, "cluster_create", map[string]any{"name": "lab", "dry_run": true}); !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would make the cluster lab of pve1, at 192.0.2.11"}) || len(p.Requests("POST /cluster/config")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}
	if msg := s.CallErr(t, "cluster_create", map[string]any{"name": "-lab"}); !strings.Contains(msg, "not a name PVE takes") {
		t.Errorf("a bad name = %q", msg)
	}
	if dry := s.Call(t, "cluster_create", map[string]any{"name": "lab", "links": []string{"198.51.100.11"}, "dry_run": true}); !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would make the cluster lab of pve1, at 198.51.100.11"}) {
		t.Errorf("a dry run on a link of its own = %v", dry)
	}
	for _, c := range []struct {
		links []string
		says  string
	}{
		{[]string{" ", "192.0.2.21"}, "link0's address is empty"},
		{slices.Repeat([]string{"192.0.2.21"}, 9), "8 networks at most"},
	} {
		if msg := s.CallErr(t, "cluster_create", map[string]any{"name": "lab", "links": c.links}); !strings.Contains(msg, c.says) {
			t.Errorf("links %q = %q, want %q", c.links, msg, c.says)
		}
	}

	got := s.Call(t, "cluster_create", map[string]any{"name": "lab", "links": []string{"192.0.2.11", "198.51.100.11"}})
	if sent := p.Last("POST /cluster/config"); sent.Sent("clustername") != `"lab"` || sent.Sent("link0") != `"192.0.2.11"` || sent.Sent("link1") != `"198.51.100.11"` {
		t.Errorf("making the cluster sent %s", sent.Body)
	}
	task := acctest.Object(t, got["task"], "task")
	if got["cluster"] != "lab" || !acctest.BoolOf(task["ok"]) || !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"made the cluster lab of pve1, at 192.0.2.11"}) {
		t.Errorf("making the cluster = %v", got)
	}

	if again := s.Call(t, "cluster_create", map[string]any{"name": "lab"}); !strings.Contains(acctest.Str(again["note"]), "already in the cluster lab") || len(p.Requests("POST /cluster/config")) != 1 {
		t.Errorf("making it again = %v", again)
	}
	if msg := s.CallErr(t, "cluster_create", map[string]any{"name": "other"}); !strings.Contains(msg, "one cluster only") {
		t.Errorf("a second cluster = %q", msg)
	}
}

// joining is a canned node on its own, pve3, which takes root's password and joins the cluster when asked, coming online in it.
func joining(t *testing.T, p *pvetest.Server) *pvetest.Server {
	t.Helper()

	n := pvetest.New(t)
	loginAnswered(n)
	n.Answer("GET /cluster/status", alone("pve3", "192.0.2.13"))
	n.AnswerWhen("GET /cluster/resources", "type", "vm", `[]`)
	upid := pvetest.UPID("pve3", "clusterjoin", "", "root@pam", ago(time.Second))
	n.Answer("POST /cluster/config/join", `"`+upid+`"`)
	n.Then("POST /cluster/config/join", func(pvetest.Request) {
		joined := `{"type":"cluster","name":"lab","nodes":3,"quorate":1},
			{"type":"node","name":"pve1","nodeid":1,"online":1,"local":%d,"ip":"192.0.2.11"},
			{"type":"node","name":"pve2","nodeid":2,"online":0,"ip":"192.0.2.12"},
			{"type":"node","name":"pve3","nodeid":3,"online":1,"local":%d,"ip":"192.0.2.13"}`
		// the certificate the cluster signs it is made up, and another than the one it shows, which a canned node cannot change
		join := strings.Replace(joinInfo, `]}`, `,{"name":"pve3","nodeid":3,"pve_addr":"192.0.2.13","pve_fp":"`+pbsFingerprint+`","quorum_votes":1}]}`, 1)
		p.Answer("GET /cluster/status", "["+fmt.Sprintf(joined, 1, 0)+"]")
		p.Answer("GET /cluster/config/join", join)
		// the node added is in the cluster too, as it says itself
		n.Answer("GET /cluster/status", "["+fmt.Sprintf(joined, 0, 1)+"]")
		n.Answer("GET /cluster/config/join", join)
	})
	p.Answer("GET /nodes/pve3/tasks/"+upid+"/status", `{"status":"stopped","exitstatus":"OK","upid":"`+upid+`"}`)
	p.Answer("GET /nodes/pve3/tasks", `[]`)

	return n
}

// A node on its own is added by asking it, as root, to join by way of the node the cluster says to: its address, its certificate and root's password.
// It is followed from the cluster, and the certificate the cluster signed it is said, with the node still showing its old one when the wait is over.
func TestANodeIsAddedByWayOfTheCluster(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	loginAnswered(p)
	p.Answer("GET /cluster/config/join", joinInfo)
	n := joining(t, p)
	s := session(t, p, asRoot(t, p))
	args := map[string]any{"address": n.URL, "fingerprint": n.Fingerprint()}

	dry := s.Call(t, "cluster_join", map[string]any{"address": n.URL, "fingerprint": n.Fingerprint(), "dry_run": true})
	if dry["node"] != "pve3" || !slices.Equal(acctest.Strs(t, dry["changes"], "changes"), []string{"would add pve3 to the cluster lab, by way of pve1 at 192.0.2.11"}) || len(n.Requests("POST /cluster/config/join")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}

	got := s.Call(t, "cluster_join", map[string]any{"address": n.URL, "fingerprint": n.Fingerprint(), "links": []string{"192.0.2.13"}, "wait": 1})
	if sent := n.Last("POST /cluster/config/join"); sent.Sent("hostname") != `"192.0.2.11"` || sent.Sent("fingerprint") != `"11:11"` || sent.Sent("password") != `"`+rootPassword+`"` || sent.Sent("link0") != `"192.0.2.13"` {
		t.Errorf("joining sent %s", sent.Body)
	}
	if !acctest.BoolOf(acctest.Object(t, got["task"], "task")["ok"]) || len(acctest.Rows(t, got["nodes"], "nodes")) != 3 || !strings.Contains(acctest.Str(got["note"]), "with the fingerprint "+pbsFingerprint+", and it still shows its old one") {
		t.Errorf("joining = %v", got)
	}
	s.Secret(rootPassword)
	if report := s.LeakReport(); report != "" {
		t.Error(report)
	}

	if again := s.Call(t, "cluster_join", args); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing: pve3 is already in the cluster lab") || len(n.Requests("POST /cluster/config/join")) != 1 {
		t.Errorf("joining again = %v", again)
	}

	// given the fingerprint the cluster lists for it, it is found without being asked, as its API may show its old certificate a while: asking it would
	// fail, as it shows another
	if again := s.Call(t, "cluster_join", map[string]any{"address": n.URL, "fingerprint": pbsFingerprint}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing: pve3 is already in the cluster lab") {
		t.Errorf("joining again by the cluster's fingerprint = %v", again)
	}
}

// A node is not asked to join when it cannot be: the cluster is not one yet, the node has guests, or it is given a fingerprint that is not one.
func TestANodeThatCannotJoinIsNotAsked(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	loginAnswered(p)
	p.Answer("GET /cluster/config/join", joinInfo)
	n := joining(t, p)
	n.AnswerWhen("GET /cluster/resources", "type", "vm", `[{"type":"qemu","vmid":100,"name":"old","node":"pve3","status":"stopped"}]`)
	s := session(t, p, asRoot(t, p))

	if msg := s.CallErr(t, "cluster_join", map[string]any{"address": n.URL, "fingerprint": n.Fingerprint()}); !strings.Contains(msg, "pve3 has guests (100 (old))") {
		t.Errorf("a node with guests = %q", msg)
	}
	if msg := s.CallErr(t, "cluster_join", map[string]any{"address": n.URL, "fingerprint": "AB:CD"}); !strings.Contains(msg, "fingerprint") {
		t.Errorf("a fingerprint that is not one = %q", msg)
	}

	// a cluster just made is not quorate for a moment, and PVE would refuse the node
	waiting := cluster(t)
	loginAnswered(waiting)
	waiting.Answer("GET /cluster/config/join", joinInfo)
	waiting.Answer("GET /cluster/status", `[{"type":"cluster","name":"lab","nodes":1,"quorate":0},{"type":"node","name":"pve1","nodeid":1,"online":1,"local":1,"ip":"192.0.2.11"}]`)
	if msg := session(t, waiting, asRoot(t, waiting)).CallErr(t, "cluster_join", map[string]any{"address": n.URL, "fingerprint": n.Fingerprint()}); !strings.Contains(msg, "not quorate, and PVE adds no node") {
		t.Errorf("joining a cluster that is not quorate = %q", msg)
	}

	single := pvetest.New(t)
	single.Answer("GET /cluster/status", alone("pve1", "192.0.2.11"))
	if msg := session(t, single, asRoot(t, single)).CallErr(t, "cluster_join", map[string]any{"address": n.URL, "fingerprint": n.Fingerprint()}); !strings.Contains(msg, "cluster_create makes one") {
		t.Errorf("joining a node on its own = %q", msg)
	}
	if len(n.Requests("POST /cluster/config/join")) != 0 {
		t.Errorf("a node that could not join was asked to: %v", n.Calls())
	}
}

// A join the node gives up on is answered as soon as it does, with what the node said last, and not waited out.
func TestAJoinThatFailsSaysWhy(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	loginAnswered(p)
	p.Answer("GET /cluster/config/join", joinInfo)
	n := pvetest.New(t)
	loginAnswered(n)
	n.Answer("GET /cluster/status", alone("pve3", "192.0.2.13"))
	n.AnswerWhen("GET /cluster/resources", "type", "vm", `[]`)
	upid := pvetest.UPID("pve3", "clusterjoin", "", "root@pam", ago(time.Second))
	n.Answer("POST /cluster/config/join", `"`+upid+`"`)
	n.Answer("GET /nodes/pve3/tasks/"+upid+"/status", `{"status":"stopped","exitstatus":"Cluster join aborted!","upid":"`+upid+`"}`)
	n.Answer("GET /nodes/pve3/tasks", `[]`)
	n.Answer("GET /nodes/pve3/tasks/"+upid+"/log", `[{"n":1,"t":"Request addition of this node"},{"n":2,"t":"An error occurred on the cluster node: cluster not ready - no quorum?"},{"n":3,"t":"TASK ERROR: Cluster join aborted!"}]`)
	s := session(t, p, asRoot(t, p))

	start := time.Now()
	msg := s.CallErr(t, "cluster_join", map[string]any{"address": n.URL, "fingerprint": n.Fingerprint(), "wait": 600})
	if !strings.Contains(msg, "pve3 did not join the cluster: Cluster join aborted!: An error occurred on the cluster node: cluster not ready - no quorum?") || time.Since(start) > 30*time.Second {
		t.Errorf("a join that fails = %q, after %s", msg, time.Since(start))
	}
}

// A node is removed only once it is off, never the node asked, and only with confirm: without it the answer says what would go, its guests among it.
func TestRemovingANodeNeedsItOffAndConfirm(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	loginAnswered(p)
	p.Answer("GET /cluster/config/join", joinInfo)
	p.Answer("DELETE /cluster/config/nodes/pve2", `null`)
	s := session(t, p, asRoot(t, p))

	asked := s.Call(t, "cluster_node_remove", map[string]any{"node": "pve2"})
	goes := acctest.Strs(t, asked["would_go"], "would_go")
	if !acctest.IsBool(asked["removed"], false) || len(goes) != 2 || !strings.HasPrefix(goes[0], "pve2 from the cluster lab") || !strings.Contains(goes[1], "guest 102 (spare)") || len(p.Requests("DELETE /cluster/config/nodes/pve2")) != 0 {
		t.Errorf("without confirm = %v", asked)
	}
	if msg := s.CallErr(t, "cluster_node_remove", map[string]any{"node": "pve1"}); !strings.Contains(msg, "the node this MCP server asks") {
		t.Errorf("removing the node asked = %q", msg)
	}
	if msg := s.CallErr(t, "cluster_node_remove", map[string]any{"node": "pve9"}); !strings.Contains(msg, "it has pve1, pve2") {
		t.Errorf("removing a node it does not have = %q", msg)
	}

	if got := s.Call(t, "cluster_node_remove", map[string]any{"node": "pve2", "confirm": true}); !acctest.BoolOf(got["removed"]) || got["would_go"] != nil {
		t.Errorf("with confirm = %v", got)
	}
	p.Last("DELETE /cluster/config/nodes/pve2")

	p.Answer("GET /cluster/status", `[{"type":"cluster","name":"lab","nodes":2,"quorate":1},{"type":"node","name":"pve1","nodeid":1,"online":1,"local":1},{"type":"node","name":"pve2","nodeid":2,"online":1}]`)
	if msg := s.CallErr(t, "cluster_node_remove", map[string]any{"node": "pve2", "confirm": true}); !strings.Contains(msg, "pve2 is online: switch it off first") {
		t.Errorf("removing a node that is on = %q", msg)
	}

	// one of two nodes off leaves the cluster without quorum, which only a command on the node that is up gives back
	p.Answer("GET /cluster/status", `[{"type":"cluster","name":"lab","nodes":2,"quorate":0},{"type":"node","name":"pve1","nodeid":1,"online":1,"local":1},{"type":"node","name":"pve2","nodeid":2,"online":0}]`)
	if got := s.Call(t, "cluster_node_remove", map[string]any{"node": "pve2"}); !strings.Contains(acctest.Str(got["note"]), "nothing was removed: the cluster lab is not quorate with pve2 off") || !strings.Contains(acctest.Str(got["note"]), "`pvecm expected 1`") {
		t.Errorf("without confirm, without quorum = %v", got)
	}
	if msg := s.CallErr(t, "cluster_node_remove", map[string]any{"node": "pve2", "confirm": true}); !strings.Contains(msg, "`pvecm expected 1` lets the cluster go on") || len(p.Requests("DELETE /cluster/config/nodes/pve2")) != 1 {
		t.Errorf("with confirm, without quorum = %q", msg)
	}
}

// A node in another cluster, or named as one of the cluster's own, is refused; with no root password nothing is asked; and a join PVE refuses says
// so.
func TestAJoinThatCannotBeIsRefused(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	loginAnswered(p)
	p.Answer("GET /cluster/config/join", joinInfo)
	s := session(t, p, asRoot(t, p))

	elsewhere := pvetest.New(t)
	loginAnswered(elsewhere)
	elsewhere.Answer("GET /cluster/status", `[{"type":"cluster","name":"other","nodes":1,"quorate":1},{"type":"node","name":"pve3","nodeid":1,"online":1,"local":1,"ip":"192.0.2.13"}]`)
	elsewhere.Answer("GET /cluster/config/join", `{"nodelist":[{"name":"pve3","nodeid":1,"pve_addr":"192.0.2.13","pve_fp":"33:33","quorum_votes":1}]}`)
	twin := pvetest.New(t)
	loginAnswered(twin)
	twin.Answer("GET /cluster/status", alone("pve2", "192.0.2.22"))
	refusing := pvetest.New(t)
	loginAnswered(refusing)
	refusing.Answer("GET /cluster/status", alone("pve3", "192.0.2.13"))
	refusing.AnswerWhen("GET /cluster/resources", "type", "vm", `[]`)
	refusing.Fail("POST /cluster/config/join", 500, "corosync authkey is missing")

	for _, c := range []struct {
		node *pvetest.Server
		says string
	}{
		{elsewhere, "is in the cluster other already, and a node is in one cluster only"},
		{twin, "the cluster lab has a node named pve2 already"},
		{refusing, "asking pve3 to join the cluster lab: "},
	} {
		if msg := s.CallErr(t, "cluster_join", map[string]any{"address": c.node.URL, "fingerprint": c.node.Fingerprint()}); !strings.Contains(msg, c.says) {
			t.Errorf("joining = %q, want %q", msg, c.says)
		}
	}
	if msg := session(t, p, writes).CallErr(t, "cluster_join", map[string]any{"address": twin.URL, "fingerprint": twin.Fingerprint()}); !strings.Contains(msg, "--root-password-file") {
		t.Errorf("joining with no root password = %q", msg)
	}
}

// A cluster too few of whose nodes are up says so when read, and a node on its own has no node to remove.
func TestAClusterNotQuorateOrNotOneIsSaidSo(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/config/join", joinInfo)
	p.Answer("GET /cluster/status", `[{"type":"cluster","name":"lab","nodes":2,"quorate":0},{"type":"node","name":"pve1","nodeid":1,"online":1,"local":1,"ip":"192.0.2.11"},{"type":"node","name":"pve2","nodeid":2,"online":0,"ip":"192.0.2.12"}]`)
	if got := session(t, p, writes).Call(t, "cluster_get", nil); !strings.Contains(acctest.Str(got["note"]), "the cluster is not quorate: too few of its nodes are up") {
		t.Errorf("a cluster not quorate = %v", got)
	}

	single := pvetest.New(t)
	single.Answer("GET /cluster/status", alone("pve1", "192.0.2.11"))
	if msg := session(t, single, asRoot(t, single)).CallErr(t, "cluster_node_remove", map[string]any{"node": "pve2", "confirm": true}); !strings.Contains(msg, "pve1 is in no cluster, so it has no node to remove") {
		t.Errorf("removing from a node on its own = %q", msg)
	}
}

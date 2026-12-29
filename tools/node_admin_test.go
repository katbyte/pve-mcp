package tools

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// pve1Network is pve1's network: its bridge vmbr0 on the card eno1, carrying its address and gateway, and a spare card eno2.
const pve1Network = `[
	{"iface":"vmbr0","type":"bridge","active":1,"autostart":1,"cidr":"192.0.2.11/24","address":"192.0.2.11","netmask":"24","gateway":"192.0.2.1","bridge_ports":"eno1","bridge_stp":"off","families":["inet"],"method":"static","priority":3},
	{"iface":"eno1","type":"eth","active":1,"exists":1,"families":["inet"],"method":"manual"},
	{"iface":"eno2","type":"eth","active":1,"exists":1,"families":["inet"],"method":"manual"}`

// A bridge is made and changed on a node, the changes wait and are shown as a diff, then are applied or taken back; one carrying the node's way out
// is never removed.
func TestANodesNetworkIsChangedAndApplied(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := pvetest.UPID("pve1", "srvreload", "networking", "root@pam!mcp", time.Now().Unix())
	diff := "--- /etc/network/interfaces\n+++ /etc/network/interfaces.new\n+auto vmbr9\n+iface vmbr9 inet static\n"
	p.Answer("GET /nodes/pve1/network", pve1Network+`]`)
	p.Then("POST /nodes/pve1/network", func(pvetest.Request) {
		p.AnswerWith("GET /nodes/pve1/network", pve1Network+`,{"iface":"vmbr9","type":"bridge","autostart":1,"cidr":"10.98.0.1/24","bridge_ports":"","comments":"lab\n"}]`, map[string]string{"changes": diff})
	})
	p.Answer("POST /nodes/pve1/network", `null`)
	p.Answer("PUT /nodes/pve1/network/vmbr9", `null`)
	p.Answer("PUT /nodes/pve1/network", `"`+upid+`"`)
	p.Then("PUT /nodes/pve1/network", func(pvetest.Request) { ended(p, upid, "srvreload", "networking") })
	p.Answer("DELETE /nodes/pve1/network", `null`)
	p.Answer("DELETE /nodes/pve1/network/eno2", `null`)
	s := session(t, p, everything)

	listed := s.Call(t, "node_network_list", map[string]any{"node": "pve1"})
	rows := acctest.Rows(t, listed["interfaces"], "interfaces")
	if len(rows) != 3 || rows[2]["iface"] != "vmbr0" || !slices.Equal(acctest.Strs(t, rows[2]["ports"], "ports"), []string{"eno1"}) || acctest.Object(t, rows[2]["settings"], "settings")["bridge_stp"] != "off" || listed["pending"] != nil {
		t.Fatalf("node_network_list = %v", listed)
	}

	made := s.Call(t, "node_network_set", map[string]any{"node": "pve1", "iface": "vmbr9", "type": "bridge", "settings": map[string]any{"cidr": "10.98.0.1/24", "autostart": "1", "comments": "lab"}})
	if sent := sentAs(p.Last("POST /nodes/pve1/network"), "iface", "type", "cidr"); sent["iface"] != `"vmbr9"` || sent["type"] != `"bridge"` || sent["cidr"] != `"10.98.0.1/24"` {
		t.Errorf("making vmbr9 sent %v", sent)
	}
	if acctest.Object(t, made["interface"], "interface")["comment"] != "lab" || len(acctest.Strs(t, made["pending"], "pending")) != 4 || !strings.Contains(acctest.Str(made["note"]), "node_network_apply") || len(acctest.Strs(t, made["changes"], "changes")) != 4 {
		t.Errorf("node_network_set = %v", made)
	}

	s.Call(t, "node_network_set", map[string]any{"node": "pve1", "iface": "vmbr9", "settings": map[string]any{"comments": "the lab", "cidr": "10.98.0.1/24"}})
	if sent := sentAs(p.Last("PUT /nodes/pve1/network/vmbr9"), "type", "comments", "cidr"); sent["type"] != `"bridge"` || sent["comments"] != `"the lab"` || sent["cidr"] != "" {
		t.Errorf("changing vmbr9 sent %v", sent)
	}
	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"node": "pve1", "iface": "vmbr9", "type": "bond", "settings": map[string]any{"mtu": "9000"}}, "its kind is not changed"},
		{map[string]any{"node": "pve1", "iface": "vmbr7", "settings": map[string]any{"mtu": "9000"}}, "give type to make one"},
	} {
		if msg := s.CallErr(t, "node_network_set", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("node_network_set %v = %q, want %q", c.args, msg, c.says)
		}
	}

	if msg := s.CallErr(t, "node_network_delete", map[string]any{"node": "pve1", "iface": "vmbr0", "confirm": true}); !strings.Contains(msg, "its gateway") {
		t.Errorf("removing the bridge with the gateway = %q", msg)
	}
	if asked := s.Call(t, "node_network_delete", map[string]any{"node": "pve1", "iface": "eno1"}); !slices.Contains(acctest.Strs(t, asked["would_go"], "would_go"), "its place in vmbr0") {
		t.Errorf("removing a bridge's card = %v", asked)
	}
	if gone := s.Call(t, "node_network_delete", map[string]any{"node": "pve1", "iface": "eno2", "confirm": true}); !acctest.BoolOf(gone["removed"]) || !strings.Contains(acctest.Str(gone["note"]), "node_network_apply") {
		t.Errorf("node_network_delete = %v", gone)
	}

	if dry := s.Call(t, "node_network_apply", map[string]any{"node": "pve1", "dry_run": true}); !slices.Equal(acctest.Strs(t, dry["pending"], "pending"), strings.Split(strings.TrimSpace(diff), "\n")) || len(p.Requests("PUT /nodes/pve1/network")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}
	if applied := s.Call(t, "node_network_apply", map[string]any{"node": "pve1", "wait": 5}); !acctest.BoolOf(acctest.Object(t, applied["task"], "task")["ok"]) {
		t.Errorf("node_network_apply = %v", applied)
	}
	p.Then("DELETE /nodes/pve1/network", func(pvetest.Request) { p.Answer("GET /nodes/pve1/network", pve1Network+`]`) })
	if back := s.Call(t, "node_network_apply", map[string]any{"node": "pve1", "revert": true}); len(acctest.Strs(t, back["changes"], "changes")) != 1 || len(p.Requests("DELETE /nodes/pve1/network")) != 1 {
		t.Errorf("taking the changes back = %v", back)
	}
	if again := s.Call(t, "node_network_apply", map[string]any{"node": "pve1"}); !strings.Contains(acctest.Str(again["note"]), "has no network changes waiting") {
		t.Errorf("nothing waiting = %v", again)
	}
}

// A node's name servers, time zone, hosts file lines and own settings are read and changed, each sent only when it differs.
func TestANodesSettingsAreReadAndChanged(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/dns", `{"search":"example.net","dns1":"192.0.2.53"}`)
	p.Answer("GET /nodes/pve1/time", `{"timezone":"UTC","time":1798200000,"localtime":1798200000}`)
	p.Answer("GET /nodes/pve1/hosts", `{"data":"127.0.0.1 localhost.localdomain localhost\n# the nodes\n192.0.2.11 pve1.example.net pve1\n","digest":"h1"}`)
	p.Answer("GET /nodes/pve1/config", `{"wakeonlan":"52:54:00:00:01:11","digest":"c1"}`)
	for _, call := range []string{"PUT /nodes/pve1/dns", "PUT /nodes/pve1/time", "POST /nodes/pve1/hosts", "PUT /nodes/pve1/config"} {
		p.Answer(call, `null`)
	}
	s := session(t, p, everything)

	got := s.Call(t, "node_settings_get", map[string]any{"node": "pve1"})
	if !slices.Equal(acctest.Strs(t, got["dns_servers"], "dns_servers"), []string{"192.0.2.53"}) || len(acctest.Rows(t, got["hosts"], "hosts")) != 2 || acctest.Object(t, got["settings"], "settings")["digest"] != nil || got["time"] == "" {
		t.Fatalf("node_settings_get = %v", got)
	}

	changed := s.Call(t, "node_settings_set", map[string]any{"node": "pve1", "dns_servers": []any{"192.0.2.53", "192.0.2.54"}, "timezone": "Europe/Berlin", "hosts": map[string]any{"192.0.2.11": "pve1.example.net pve1 web", "192.0.2.50": "nas.example.net nas"}, "settings": map[string]any{"description": "the lab's first node"}, "remove": []any{"wakeonlan"}})
	if changes := acctest.Strs(t, changed["changes"], "changes"); len(changes) != 6 {
		t.Errorf("node_settings_set changes = %v", changes)
	}
	if sent := sentAs(p.Last("PUT /nodes/pve1/dns"), "search", "dns1", "dns2", "dns3"); sent["search"] != `"example.net"` || sent["dns2"] != `"192.0.2.54"` || sent["dns3"] != "" {
		t.Errorf("the name servers sent %v", sent)
	}
	if p.Last("PUT /nodes/pve1/time").Sent("timezone") != `"Europe/Berlin"` {
		t.Errorf("the time zone sent %s", p.Last("PUT /nodes/pve1/time").Body)
	}
	if hosts := p.Last("POST /nodes/pve1/hosts"); hosts.Sent("data") != `"127.0.0.1 localhost.localdomain localhost\n# the nodes\n192.0.2.11 pve1.example.net pve1 web\n192.0.2.50 nas.example.net nas\n"` || hosts.Sent("digest") != `"h1"` {
		t.Errorf("the hosts file sent %s", hosts.Body)
	}
	if sent := sentAs(p.Last("PUT /nodes/pve1/config"), "description", "delete", "digest"); sent["description"] != `"the lab's first node"` || sent["delete"] != `"wakeonlan"` || sent["digest"] != `"c1"` {
		t.Errorf("the node's settings sent %v", sent)
	}

	if same := s.Call(t, "node_settings_set", map[string]any{"node": "pve1", "dns_search": "example.net", "timezone": "UTC", "hosts": map[string]any{"192.0.2.11": "pve1.example.net  pve1"}}); !strings.Contains(acctest.Str(same["note"]), "nothing needed doing") || len(p.Requests("PUT /nodes/pve1/dns")) != 1 {
		t.Errorf("settings already as asked = %v", same)
	}
	s.Call(t, "node_settings_set", map[string]any{"node": "pve1", "hosts_remove": []any{"pve1"}, "dry_run": true})
	if len(p.Requests("POST /nodes/pve1/hosts")) != 1 {
		t.Error("a dry run wrote the hosts file")
	}
	if msg := s.CallErr(t, "node_settings_set", map[string]any{"node": "pve1", "dns_servers": []any{"192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.4"}}); !strings.Contains(msg, "three at most") {
		t.Errorf("four name servers = %q", msg)
	}
}

// A node's services are listed and restarted, a service already as asked is left alone, and stopping the API is refused.
func TestANodesServicesAreListedAndControlled(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := pvetest.UPID("pve1", "srvrestart", "cron", "root@pam!mcp", time.Now().Unix())
	p.Answer("GET /nodes/pve1/services", `[
		{"service":"pveproxy","name":"pveproxy","desc":"PVE API Proxy Server","state":"running","active-state":"active","unit-state":"enabled"},
		{"service":"cron","name":"cron","desc":"Regular background program processing daemon","state":"running","active-state":"active","unit-state":"enabled"},
		{"service":"postfix","name":"postfix","desc":"Postfix Mail Transport Agent","state":"dead","active-state":"inactive","unit-state":"enabled"}]`)
	p.Answer("POST /nodes/pve1/services/cron/restart", `"`+upid+`"`)
	p.Then("POST /nodes/pve1/services/cron/restart", func(pvetest.Request) { ended(p, upid, "srvrestart", "cron") })
	s := session(t, p, everything)

	if rows := acctest.Rows(t, s.Call(t, "node_service_list", map[string]any{"node": "pve1"})["services"], "services"); len(rows) != 3 || rows[0]["service"] != "cron" || acctest.BoolOf(rows[1]["running"]) {
		t.Errorf("node_service_list = %v", rows)
	}
	if got := s.Call(t, "node_service_control", map[string]any{"node": "pve1", "service": "cron", "action": "restart", "wait": 5}); !acctest.BoolOf(acctest.Object(t, got["task"], "task")["ok"]) || acctest.Object(t, got["service"], "service")["service"] != "cron" {
		t.Errorf("restarting cron = %v", got)
	}
	for _, args := range []map[string]any{{"service": "cron", "action": "start"}, {"service": "postfix", "action": "stop"}} {
		if got := s.Call(t, "node_service_control", with(args, "node", "pve1")); !strings.Contains(acctest.Str(got["note"]), "nothing needed doing") {
			t.Errorf("%v = %v", args, got)
		}
	}
	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"node": "pve1", "service": "pveproxy", "action": "stop"}, "restart it instead"},
		{map[string]any{"node": "pve1", "service": "nothere", "action": "start"}, "runs no service"},
		{map[string]any{"node": "pve1", "service": "cron", "action": "kill"}, "is not start, stop, restart or reload"},
	} {
		if msg := s.CallErr(t, "node_service_control", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%v = %q, want %q", c.args, msg, c.says)
		}
	}
}

// A node is rebooted only with its guests named, one off is woken, and one is put into maintenance only when it is not already.
func TestNodesArePoweredAndPutIntoMaintenance(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("POST /nodes/pve1/status", `null`)
	p.Answer("POST /nodes/pve2/wakeonlan", `"52:54:00:00:01:12"`)
	p.Answer("GET /cluster/ha/status/manager_status", `{"manager_status":{"master_node":"pve1","node_status":{"pve1":"online","pve2":"unknown"}},"lrm_status":{},"quorum":{"quorate":"1"}}`)
	p.Answer("PUT /nodes/pve1/maintenance", `null`)
	s := session(t, p, everything)

	if msg := s.CallErr(t, "node_power", map[string]any{"node": "pve1", "action": "reboot"}); !strings.Contains(msg, "runs 100 (web): give with_guests") {
		t.Errorf("rebooting a node running guests = %q", msg)
	}
	rebooted := s.Call(t, "node_power", map[string]any{"node": "pve1", "action": "reboot", "with_guests": true})
	if p.Last("POST /nodes/pve1/status").Sent("command") != `"reboot"` || len(acctest.Strs(t, rebooted["changes"], "changes")) != 2 || !strings.Contains(acctest.Str(rebooted["note"]), "the node this server asks") {
		t.Errorf("node_power reboot = %v", rebooted)
	}
	if woken := s.Call(t, "node_power", map[string]any{"node": "pve2", "action": "wake"}); woken["mac"] != "52:54:00:00:01:12" {
		t.Errorf("waking pve2 = %v", woken)
	}
	for _, args := range []map[string]any{{"node": "pve1", "action": "wake"}, {"node": "pve2", "action": "shutdown"}} {
		if got := s.Call(t, "node_power", args); !strings.Contains(acctest.Str(got["note"]), "nothing needed doing") {
			t.Errorf("%v = %v", args, got)
		}
	}
	if msg := s.CallErr(t, "node_power", map[string]any{"node": "pve2", "action": "reboot"}); !strings.Contains(msg, "wake starts it") {
		t.Errorf("rebooting a node that is off = %q", msg)
	}

	s.Call(t, "node_maintenance", map[string]any{"node": "pve1", "maintenance": true})
	if p.Last("PUT /nodes/pve1/maintenance").Sent("maintenance-mode") != `"enable"` {
		t.Errorf("node_maintenance sent %s", p.Last("PUT /nodes/pve1/maintenance").Body)
	}
	if got := s.Call(t, "node_maintenance", map[string]any{"node": "pve1", "maintenance": false}); !strings.Contains(acctest.Str(got["note"]), "out of maintenance already") {
		t.Errorf("a node out of maintenance = %v", got)
	}
}

// A node's network, settings, services, power and maintenance are refused what PVE would refuse, left alone when already as asked, and only described
// on a dry run.
func TestANodesPartsAreRefusedLeftAloneOrOnlyDescribed(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	diff := "--- /etc/network/interfaces\n+++ /etc/network/interfaces.new\n+auto vmbr1\n"
	p.AnswerWith("GET /nodes/pve1/network", pve1Network+`,{"iface":"vmbr1","type":"bridge","cidr":"10.98.0.1/24","bridge_ports":""}]`, map[string]string{"changes": diff})
	p.Answer("GET /nodes/pve1/dns", `{"search":"example.net","dns1":"192.0.2.53"}`)
	p.Answer("GET /nodes/pve1/time", `{"timezone":"UTC","time":1798200000,"localtime":1798200000}`)
	p.Answer("GET /nodes/pve1/hosts", `{"data":"127.0.0.1 localhost\n","digest":"h1"}`)
	p.Answer("GET /nodes/pve1/config", `{"digest":"c1"}`)
	p.Answer("GET /nodes/pve1/services", `[{"service":"cron","name":"cron","state":"running","active-state":"active","unit-state":"enabled"}]`)
	p.Answer("GET /cluster/ha/status/manager_status", `{"manager_status":{"master_node":"pve1","node_status":{"pve1":"maintenance","pve2":"unknown"}},"lrm_status":{},"quorum":{"quorate":"1"}}`)
	s := session(t, p, everything)

	s.Call(t, "node_network_list", map[string]any{"node": "pve1", "type": "bridge"})
	if p.Last("GET /nodes/pve1/network").Query.Get("type") != "bridge" {
		t.Errorf("listing only bridges asked %v", p.Last("GET /nodes/pve1/network").Query)
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"node_network_set", map[string]any{"node": "pve1", "iface": "vmbr7", "type": "bridge", "remove": []any{"gateway"}}, "pve1 has no vmbr7 to take settings away from"},
		{"node_network_set", map[string]any{"node": "pve1", "iface": "vmbr1"}, "give settings to set or remove to take away"},
		{"node_network_delete", map[string]any{"node": "pve1", "iface": "vmbr7"}, "pve1 has no vmbr7: node_network_list lists what it has"},
		{"node_settings_set", map[string]any{"node": "pve1"}, "give what to change"},
		{"node_power", map[string]any{"node": "pve1", "action": "suspend"}, `action "suspend" is not reboot, shutdown or wake`},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}

	if got := s.Call(t, "node_network_set", map[string]any{"node": "pve1", "iface": "vmbr1", "settings": map[string]any{"cidr": "10.98.0.1/24"}}); !strings.Contains(acctest.Str(got["note"]), "nothing needed doing: vmbr1 on pve1 is already as asked") {
		t.Errorf("an interface already as asked = %v", got)
	}
	if gone := acctest.Strs(t, s.Call(t, "node_network_delete", map[string]any{"node": "pve1", "iface": "vmbr1"})["would_go"], "would_go"); len(gone) == 0 || !strings.Contains(gone[0], "the bridge vmbr1 on pve1 (10.98.0.1/24)") {
		t.Errorf("removing vmbr1 would take = %v", gone)
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		said string
	}{
		{"node_network_set", map[string]any{"node": "pve1", "iface": "vmbr8", "type": "bridge", "settings": map[string]any{"autostart": "1"}, "dry_run": true}, "vmbr8"},
		{"node_network_set", map[string]any{"node": "pve1", "iface": "vmbr1", "settings": map[string]any{"mtu": "9000"}, "dry_run": true}, "mtu"},
		{"node_network_apply", map[string]any{"node": "pve1", "revert": true, "dry_run": true}, "would take back the network changes waiting on pve1"},
		{"node_settings_set", map[string]any{"node": "pve1", "dns_search": "lab.example.net", "dry_run": true}, "would set the search domain from example.net to lab.example.net"},
		{"node_service_control", map[string]any{"node": "pve1", "service": "cron", "action": "restart", "dry_run": true}, "cron"},
		{"node_power", map[string]any{"node": "pve2", "action": "wake", "dry_run": true}, "would send pve2 the wake-on-LAN packet"},
		{"node_power", map[string]any{"node": "pve1", "action": "shutdown", "with_guests": true, "dry_run": true}, "would shut down pve1"},
		{"node_maintenance", map[string]any{"node": "pve1", "maintenance": false, "dry_run": true}, "would bring pve1 back from maintenance"},
	} {
		got := s.Call(t, c.tool, c.args)
		if said := strings.Join(acctest.Strs(t, got["changes"], "changes"), " "); !strings.Contains(said, c.said) {
			t.Errorf("%s's dry run = %v, want %q in what it says", c.tool, got, c.said)
		}
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}
}

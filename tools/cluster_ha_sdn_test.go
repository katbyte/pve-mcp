package tools

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// The cluster's settings are read as a change to them is written, a group of them and a list among them, and changed by only what differs.
func TestTheClustersSettingsAreReadAndChanged(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /cluster/options", `{"keyboard":"en-us","migration":{"type":"secure","network":"192.0.2.0/24"},"allowed-tags":["a","b"],"max_workers":4}`)
	p.Answer("PUT /cluster/options", `null`)
	s := session(t, p, writes)

	options := acctest.Object(t, s.Call(t, "cluster_options_get", nil)["options"], "options")
	if options["migration"] != "network=192.0.2.0/24,type=secure" || options["allowed-tags"] != "a;b" || options["max_workers"] != "4" {
		t.Errorf("cluster_options_get = %v", options)
	}

	got := s.Call(t, "cluster_options_set", map[string]any{"settings": map[string]any{"keyboard": "de", "migration": "network=192.0.2.0/24,type=secure"}, "remove": []any{"max_workers", "http_proxy"}})
	sent := sentAs(p.Last("PUT /cluster/options"), "keyboard", "migration", "delete")
	if sent["keyboard"] != `"de"` || sent["migration"] != "" || sent["delete"] != `"max_workers"` {
		t.Errorf("sent %v", sent)
	}
	if changes := acctest.Strs(t, got["changes"], "changes"); !slices.Equal(changes, []string{"set keyboard from en-us to de", "took away max_workers, which was 4"}) {
		t.Errorf("changes = %v", changes)
	}

	if again := s.Call(t, "cluster_options_set", map[string]any{"settings": map[string]any{"keyboard": "en-us"}}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") || len(p.Requests("PUT /cluster/options")) != 1 {
		t.Errorf("settings already as asked = %v", again)
	}
	if msg := s.CallErr(t, "cluster_options_set", map[string]any{"settings": map[string]any{"delete": "keyboard"}}); !strings.Contains(msg, "give remove to take settings away") {
		t.Errorf("delete given as a setting = %q", msg)
	}
}

// haCluster is the canned cluster with high availability looking after web and db, a rule keeping web to pve1, and pve2's manager waiting.
func haCluster(t *testing.T) *pvetest.Server {
	t.Helper()

	p := cluster(t)
	p.Answer("GET /cluster/ha/resources", `[{"sid":"vm:100","type":"vm","state":"started","max_restart":2,"digest":"d1"},{"sid":"ct:101","type":"ct","state":"stopped","failback":0,"comment":"the db","digest":"d1"}]`)
	p.Answer("GET /cluster/ha/rules", `[{"rule":"keep-web","type":"node-affinity","resources":"vm:100","nodes":"pve1:2,pve2","strict":0,"digest":"r1"}]`)
	p.Answer("GET /cluster/ha/status/current", `[
		{"id":"quorum","type":"quorum","node":"pve1","status":"OK","quorate":1},
		{"id":"master","type":"master","node":"pve1","status":"pve1 (active, Fri Dec 25 12:00:00 2026)"},
		{"id":"lrm:pve1","type":"lrm","node":"pve1","status":"pve1 (active, Fri Dec 25 12:00:00 2026)","state":"active"},
		{"id":"lrm:pve2","type":"lrm","node":"pve2","status":"pve2 (old timestamp - dead?, Fri Dec 25 11:00:00 2026)","state":"wait_for_agent_lock"},
		{"id":"service:vm:100","type":"service","sid":"vm:100","node":"pve1","state":"started","request_state":"started"},
		{"id":"service:ct:101","type":"service","sid":"ct:101","node":"pve1","state":"stopped","request_state":"stopped"},
		{"id":"fencing","type":"fencing","node":"pve1","status":"armed","armed-state":"armed"}]`)

	return p
}

// High availability says how it is, the guests it looks after with the rules naming them, and those rules.
func TestHighAvailabilityIsRead(t *testing.T) {
	t.Parallel()

	s := session(t, haCluster(t), writes)

	status := s.Call(t, "ha_status", nil)
	nodes := acctest.Rows(t, status["nodes"], "nodes")
	if !acctest.BoolOf(status["quorate"]) || status["armed"] != "armed" || !strings.HasPrefix(acctest.Str(status["manager"]), "pve1 (active") || acctest.Num(t, status["guests"], "guests") != 2 || len(nodes) != 2 || nodes[1]["state"] != "wait_for_agent_lock" {
		t.Errorf("ha_status = %v", status)
	}

	guests := acctest.Rows(t, s.Call(t, "ha_resource_list", nil)["guests"], "guests")
	if len(guests) != 2 {
		t.Fatalf("ha_resource_list = %v", guests)
	}
	web, db := guests[0], guests[1]
	if web["name"] != "web" || web["wanted"] != "started" || web["state"] != "started" || acctest.Num(t, web["max_restart"], "max_restart") != 2 || acctest.Num(t, web["max_relocate"], "max_relocate") != 1 || !acctest.BoolOf(web["failback"]) || !slices.Equal(acctest.Strs(t, web["rules"], "rules"), []string{"keep-web"}) {
		t.Errorf("web = %v", web)
	}
	if db["sid"] != "ct:101" || db["wanted"] != "stopped" || acctest.BoolOf(db["failback"]) || db["comment"] != "the db" || len(acctest.Strs(t, db["rules"], "rules")) != 0 {
		t.Errorf("db = %v", db)
	}

	rules := acctest.Rows(t, s.Call(t, "ha_rule_list", nil)["rules"], "rules")
	if len(rules) != 1 || !slices.Equal(acctest.Strs(t, rules[0]["nodes"], "nodes"), []string{"pve1:2", "pve2"}) || acctest.BoolOf(rules[0]["strict"]) || !acctest.BoolOf(rules[0]["enabled"]) {
		t.Errorf("ha_rule_list = %v", rules)
	}
}

// A guest is looked after as it is now unless told otherwise, changed by only what differs with the digest it was read with, and let go only with
// confirm.
func TestHighAvailabilityLooksAfterAGuestAsAsked(t *testing.T) {
	t.Parallel()

	p := haCluster(t)
	p.Answer("POST /cluster/ha/resources", `null`)
	p.Answer("PUT /cluster/ha/resources/vm:100", `null`)
	p.Answer("DELETE /cluster/ha/resources/ct:101", `null`)
	s := session(t, p, everything)

	s.Call(t, "ha_resource_add", map[string]any{"guest": "spare", "max_restart": 0})
	if sent := sentAs(p.Last("POST /cluster/ha/resources"), "sid", "state", "max_restart"); sent["sid"] != `"vm:102"` || sent["state"] != `"stopped"` || sent["max_restart"] != `"0"` {
		t.Errorf("ha_resource_add sent %v", sent)
	}
	if again := s.Call(t, "ha_resource_add", map[string]any{"guest": "web"}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") || len(p.Requests("POST /cluster/ha/resources")) != 1 {
		t.Errorf("a guest looked after already = %v", again)
	}
	if msg := s.CallErr(t, "ha_resource_add", map[string]any{"guest": "spare", "state": "running"}); !strings.Contains(msg, "started, stopped, disabled, ignored") {
		t.Errorf("a state there is none of = %q", msg)
	}

	changed := s.Call(t, "ha_resource_update", map[string]any{"guest": "web", "state": "stopped", "max_restart": 2, "comment": ""})
	if sent := sentAs(p.Last("PUT /cluster/ha/resources/vm:100"), "state", "max_restart", "delete", "digest"); sent["state"] != `"stopped"` || sent["max_restart"] != "" || sent["delete"] != "" || sent["digest"] != `"d1"` {
		t.Errorf("ha_resource_update sent %v", sent)
	}
	if changes := acctest.Strs(t, changed["changes"], "changes"); !slices.Equal(changes, []string{"set state from started to stopped"}) {
		t.Errorf("ha_resource_update changes = %v", changes)
	}

	asked := s.Call(t, "ha_resource_remove", map[string]any{"guest": "web"})
	if goes := acctest.Strs(t, asked["would_go"], "would_go"); len(goes) != 2 || !strings.Contains(goes[1], "the rule keep-web") || acctest.BoolOf(asked["removed"]) {
		t.Errorf("without confirm = %v", asked)
	}
	if got := s.Call(t, "ha_resource_remove", map[string]any{"guest": "db", "confirm": true}); !acctest.BoolOf(got["removed"]) || len(p.Requests("DELETE /cluster/ha/resources/ct:101")) != 1 {
		t.Errorf("ha_resource_remove = %v", got)
	}
}

// Rules are made with what each kind needs, changed with the kind and digest they were read with, and removed with confirm.
func TestHighAvailabilityRulesAreMadeChangedAndRemoved(t *testing.T) {
	t.Parallel()

	p := haCluster(t)
	p.Answer("POST /cluster/ha/rules", `null`)
	p.Answer("PUT /cluster/ha/rules/keep-web", `null`)
	p.Answer("DELETE /cluster/ha/rules/keep-web", `null`)
	s := session(t, p, everything)

	s.Call(t, "ha_rule_create", map[string]any{"rule": "apart", "type": "resource-affinity", "guests": []any{"web", "db"}, "affinity": "negative"})
	if sent := sentAs(p.Last("POST /cluster/ha/rules"), "rule", "type", "resources", "affinity"); sent["resources"] != `"ct:101,vm:100"` || sent["affinity"] != `"negative"` || sent["type"] != `"resource-affinity"` {
		t.Errorf("ha_rule_create sent %v", sent)
	}
	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"rule": "r1", "type": "resource-affinity", "guests": []any{"web", "db"}}, "needs affinity"},
		{map[string]any{"rule": "r1", "type": "node-affinity", "guests": []any{"web"}}, "needs nodes"},
		{map[string]any{"rule": "r1", "type": "node-affinity", "guests": []any{"web"}, "nodes": []any{"pve9"}}, `there is no node "pve9"`},
		{map[string]any{"rule": "1st", "type": "node-affinity"}, "not a rule name"},
	} {
		if msg := s.CallErr(t, "ha_rule_create", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("ha_rule_create %v = %q, want %q", c.args, msg, c.says)
		}
	}

	s.Call(t, "ha_rule_update", map[string]any{"rule": "keep-web", "nodes": []any{"pve2:3"}, "strict": true, "guests": []any{"100"}})
	if sent := sentAs(p.Last("PUT /cluster/ha/rules/keep-web"), "nodes", "strict", "resources", "type", "digest"); sent["nodes"] != `"pve2:3"` || sent["strict"] != `"1"` || sent["resources"] != "" || sent["type"] != `"node-affinity"` || sent["digest"] != `"r1"` {
		t.Errorf("ha_rule_update sent %v", sent)
	}

	if asked := s.Call(t, "ha_rule_delete", map[string]any{"rule": "keep-web"}); !slices.Equal(acctest.Strs(t, asked["would_go"], "would_go"), []string{"the node-affinity rule keep-web, which keeps vm:100 to pve1:2, pve2"}) {
		t.Errorf("without confirm = %v", asked)
	}
	if got := s.Call(t, "ha_rule_delete", map[string]any{"rule": "keep-web", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("ha_rule_delete = %v", got)
	}
}

// High availability is disarmed and armed again, and one already as asked is left alone.
func TestHighAvailabilityIsDisarmedAndArmed(t *testing.T) {
	t.Parallel()

	p := haCluster(t)
	p.Answer("POST /cluster/ha/status/disarm-ha", `null`)
	p.Answer("POST /cluster/ha/status/arm-ha", `null`)
	p.Then("POST /cluster/ha/status/disarm-ha", func(pvetest.Request) {
		p.Answer("GET /cluster/ha/status/current", `[{"id":"quorum","type":"quorum","node":"pve1","status":"OK","quorate":1},{"id":"fencing","type":"fencing","node":"pve1","status":"disarmed","armed-state":"disarmed"}]`)
	})
	p.Then("POST /cluster/ha/status/arm-ha", func(pvetest.Request) {
		p.Answer("GET /cluster/ha/status/current", `[{"id":"fencing","type":"fencing","node":"pve1","status":"armed","armed-state":"armed"}]`)
	})
	s := session(t, p, writes)

	if again := s.Call(t, "ha_arm", nil); !strings.Contains(acctest.Str(again["note"]), "armed already") || len(p.Requests("POST /cluster/ha/status/arm-ha")) != 0 {
		t.Errorf("arming it armed = %v", again)
	}
	off := s.Call(t, "ha_disarm", nil)
	if p.Last("POST /cluster/ha/status/disarm-ha").Sent("resource-mode") != `"freeze"` || off["armed"] != "disarmed" {
		t.Errorf("ha_disarm = %v", off)
	}
	if on := s.Call(t, "ha_arm", nil); len(p.Requests("POST /cluster/ha/status/arm-ha")) != 1 || !slices.Equal(acctest.Strs(t, on["changes"], "changes"), []string{"armed high availability"}) {
		t.Errorf("ha_arm = %v", on)
	}

	// one still disarming is armed once it is disarmed, as PVE drops a request to arm before then
	p.Answer("GET /cluster/ha/status/current", `[{"id":"fencing","type":"fencing","node":"pve1","status":"disarming","armed-state":"disarming"}]`)
	reads := 0
	p.Then("GET /cluster/ha/status/current", func(pvetest.Request) {
		reads++
		if reads == 2 {
			p.Answer("GET /cluster/ha/status/current", `[{"id":"fencing","type":"fencing","node":"pve1","status":"disarmed","armed-state":"disarmed"}]`)
		}
	})
	if on := s.Call(t, "ha_arm", nil); len(p.Requests("POST /cluster/ha/status/arm-ha")) != 2 || on["armed"] != "armed" || reads < 3 {
		t.Errorf("arming one still disarming = %v, after %d reads", on, reads)
	}
}

// sdnCluster is the canned cluster with a simple zone, a vnet and a subnet made and not applied, and a vlan zone applied on pve1.
func sdnCluster(t *testing.T) *pvetest.Server {
	t.Helper()

	p := cluster(t)
	p.Answer("GET /cluster/sdn/zones", `[{"zone":"lab","type":"simple","state":"new","pending":{"ipam":"pve","dhcp":"dnsmasq"}},{"zone":"tagged","type":"vlan","bridge":"vmbr0","digest":"z2"}]`)
	p.Answer("GET /cluster/sdn/vnets", `[{"vnet":"labnet","zone":"lab","type":"vnet","alias":"the lab"}]`)
	p.AnswerWhen("GET /cluster/sdn/vnets", "pending", "1", `[{"vnet":"labnet","type":"vnet","state":"new","pending":{"zone":"lab","alias":"the lab"}}]`)
	p.Answer("GET /cluster/sdn/vnets/labnet/subnets", `[{"subnet":"lab-10.0.0.0-24","vnet":"labnet","zone":"lab","type":"subnet","state":"new","pending":{"gateway":"10.0.0.1","snat":1,"dhcp-range":[{"start-address":"10.0.0.100","end-address":"10.0.0.199"}]}}]`)
	p.Answer("GET /cluster/resources", `[{"id":"qemu/100","type":"qemu","vmid":100,"node":"pve1","status":"running"},{"id":"sdn/pve2/tagged","type":"sdn","sdn":"tagged","node":"pve2","status":"ok"},{"id":"network/pve1/fabric/tagged","type":"network","network":"tagged","network-type":"fabric","node":"pve1","status":"ok"},{"id":"network/pve1/zone/tagged","type":"network","network":"tagged","network-type":"zone","node":"pve1","status":"ok"},{"id":"network/pve1/zone/localnetwork","type":"network","network":"localnetwork","network-type":"zone","node":"pve1","status":"ok"}]`)
	p.Answer("GET /cluster/sdn/zones/lab", `{"zone":"lab","type":"simple","ipam":"pve","dhcp":"dnsmasq","digest":"z1"}`)
	p.Answer("GET /cluster/sdn/zones/tagged", `{"zone":"tagged","type":"vlan","bridge":"vmbr0","digest":"z2"}`)
	p.Answer("GET /cluster/sdn/vnets/labnet/subnets/lab-10.0.0.0-24", `{"subnet":"lab-10.0.0.0-24","vnet":"labnet","type":"subnet","gateway":"10.0.0.1","snat":1,"dhcp-range":[{"start-address":"10.0.0.100","end-address":"10.0.0.199"}],"digest":"s1"}`)
	for _, path := range []string{"controllers", "ipams", "dns", "prefix-lists", "route-maps/entries"} {
		p.Answer("GET /cluster/sdn/"+path, `[]`)
	}
	p.Answer("GET /cluster/sdn/fabrics/all", `{"fabrics":[],"nodes":[]}`)

	return p
}

// The network is listed with what waits to be applied, as it is to be once applied, and applied with a task followed to its end.
func TestTheNetworkIsListedAndApplied(t *testing.T) {
	t.Parallel()

	p := sdnCluster(t)
	upid := pvetest.UPID("pve1", "reloadnetworkall", "", "root@pam!mcp", time.Now().Unix())
	p.Answer("PUT /cluster/sdn", `"`+upid+`"`)
	p.Then("PUT /cluster/sdn", func(pvetest.Request) { ended(p, upid, "reloadnetworkall", "") })
	s := session(t, p, writes)

	listed := s.Call(t, "sdn_list", nil)
	zones := acctest.Rows(t, listed["zones"], "zones")
	if len(zones) != 2 || zones[0]["state"] != "new" || acctest.Object(t, zones[0]["settings"], "settings")["dhcp"] != "dnsmasq" || len(acctest.Rows(t, zones[0]["status"], "status")) != 0 {
		t.Fatalf("zones = %v", zones)
	}
	vnet := acctest.Rows(t, zones[0]["vnets"], "vnets")[0]
	subnet := acctest.Rows(t, vnet["subnets"], "subnets")[0]
	if settings := acctest.Object(t, subnet["settings"], "settings"); subnet["subnet"] != "10.0.0.0/24" || settings["gateway"] != "10.0.0.1" || settings["dhcp-range"] != "end-address=10.0.0.199,start-address=10.0.0.100" || acctest.Object(t, vnet["settings"], "settings")["alias"] != "the lab" {
		t.Errorf("labnet = %v", vnet)
	}
	if status := acctest.Rows(t, zones[1]["status"], "status"); len(status) != 2 || status[0]["node"] != "pve1" || status[1]["node"] != "pve2" || status[0]["status"] != "ok" || zones[1]["state"] != nil {
		t.Errorf("tagged = %v", zones[1])
	}
	if waits := acctest.Strs(t, listed["waiting"], "waiting"); !slices.Equal(waits, []string{"the zone lab (new)", "the vnet labnet (new)", "the subnet 10.0.0.0/24 of labnet (new)"}) {
		t.Errorf("waiting = %v", waits)
	}

	// a dry run shows what each node that is up would change, or why PVE would refuse it there
	p.AnswerWhen("GET /cluster/sdn/dry-run", "node", "pve1", `{"frr-diff":"","interfaces-diff":"+auto labnet\n+iface labnet\n"}`)
	dry := s.Call(t, "sdn_apply", map[string]any{"dry_run": true})
	if len(acctest.Strs(t, dry["changes"], "changes")) != 3 || len(p.Requests("PUT /cluster/sdn")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}
	if preview := acctest.Rows(t, dry["preview"], "preview"); len(preview) != 1 || preview[0]["node"] != "pve1" || !strings.Contains(acctest.Str(preview[0]["networks"]), "iface labnet") || preview[0]["refused"] != nil {
		t.Errorf("the preview = %v", dry)
	}
	p.FailWhen("GET /cluster/sdn/dry-run", "node", "pve1", 500, "cannot have two different ASNs for iBGP sessions configured")
	if dry = s.Call(t, "sdn_apply", map[string]any{"dry_run": true}); !strings.Contains(acctest.Str(acctest.Rows(t, dry["preview"], "preview")[0]["refused"]), "two different ASNs") || !strings.Contains(acctest.Str(dry["note"]), "refuse it on pve1") {
		t.Errorf("a refused preview = %v", dry)
	}
	if got := s.Call(t, "sdn_apply", nil); !acctest.BoolOf(acctest.Object(t, got["task"], "task")["ok"]) {
		t.Errorf("sdn_apply = %v", got)
	}
}

// Zones, vnets and subnets are made by PVE's names, a list among them as a list, left alone when there already, changed by what differs, and
// removed only once empty.
func TestTheNetworksPartsAreMadeChangedAndRemoved(t *testing.T) {
	t.Parallel()

	p := sdnCluster(t)
	// PVE says so for a zone with a refusal of the name, and for the rest that it does not exist
	p.Fail("GET /cluster/sdn/zones/new1", 400, "Parameter verification failed.; zone: could not find zone 'new1'")
	for _, call := range []string{"GET /cluster/sdn/vnets/web2", "GET /cluster/sdn/vnets/labnet/subnets/lab-10.0.1.0-24"} {
		p.Fail(call, 500, "sdn object does not exist")
	}
	p.Answer("GET /cluster/sdn/vnets/labnet", `{"vnet":"labnet","zone":"lab","type":"vnet","alias":"the lab","tag":5,"digest":"v1"}`)
	p.Answer("PUT /cluster/sdn/vnets/labnet", `null`)
	for _, call := range []string{"POST /cluster/sdn/zones", "POST /cluster/sdn/vnets", "POST /cluster/sdn/vnets/labnet/subnets", "PUT /cluster/sdn/zones/tagged", "PUT /cluster/sdn/vnets/labnet/subnets/lab-10.0.0.0-24", "DELETE /cluster/sdn/zones/tagged", "DELETE /cluster/sdn/vnets/labnet/subnets/lab-10.0.0.0-24"} {
		p.Answer(call, `null`)
	}
	s := session(t, p, everything)

	s.Call(t, "sdn_zone_create", map[string]any{"zone": "new1", "type": "vlan", "bridge": "vmbr0", "nodes": []any{"pve1", "pve2"}})
	if sent := sentAs(p.Last("POST /cluster/sdn/zones"), "zone", "type", "bridge", "nodes"); sent["zone"] != `"new1"` || sent["bridge"] != `"vmbr0"` || sent["nodes"] != `"pve1,pve2"` {
		t.Errorf("sdn_zone_create sent %v", sent)
	}
	if again := s.Call(t, "sdn_zone_create", map[string]any{"zone": "lab", "type": "simple"}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") {
		t.Errorf("a zone there already = %v", again)
	}
	if msg := s.CallErr(t, "sdn_zone_create", map[string]any{"zone": "Lab", "type": "simple"}); !strings.Contains(msg, "not a zone name") {
		t.Errorf("a bad name = %q", msg)
	}

	s.Call(t, "sdn_zone_update", map[string]any{"zone": "tagged", "settings": map[string]any{"mtu": "1400", "bridge": "vmbr0"}})
	if sent := sentAs(p.Last("PUT /cluster/sdn/zones/tagged"), "mtu", "bridge", "digest"); sent["mtu"] != `"1400"` || sent["bridge"] != "" || sent["digest"] != `"z2"` {
		t.Errorf("sdn_zone_update sent %v", sent)
	}

	s.Call(t, "sdn_vnet_create", map[string]any{"vnet": "web2", "zone": "tagged", "tag": 10})
	if sent := sentAs(p.Last("POST /cluster/sdn/vnets"), "vnet", "zone", "tag"); sent["vnet"] != `"web2"` || sent["zone"] != `"tagged"` || sent["tag"] != `"10"` {
		t.Errorf("sdn_vnet_create sent %v", sent)
	}

	s.Call(t, "sdn_vnet_update", map[string]any{"vnet": "labnet", "settings": map[string]any{"alias": "the lab's net"}, "remove": []any{"tag"}})
	if sent := sentAs(p.Last("PUT /cluster/sdn/vnets/labnet"), "alias", "delete", "digest"); sent["alias"] != `"the lab's net"` || sent["delete"] != `"tag"` || sent["digest"] != `"v1"` {
		t.Errorf("sdn_vnet_update sent %v", sent)
	}

	s.Call(t, "sdn_subnet_create", map[string]any{"vnet": "labnet", "subnet": "10.0.1.0/24", "gateway": "10.0.1.1", "dhcp_ranges": []any{"10.0.1.100-10.0.1.150"}})
	if sent := sentAs(p.Last("POST /cluster/sdn/vnets/labnet/subnets"), "subnet", "type", "gateway", "dhcp-range"); sent["subnet"] != `"10.0.1.0/24"` || sent["type"] != `"subnet"` || sent["dhcp-range"] != `["end-address=10.0.1.150,start-address=10.0.1.100"]` {
		t.Errorf("sdn_subnet_create sent %v", sent)
	}
	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"vnet": "labnet", "subnet": "10.0.1.5/24"}, "not where its addresses start"},
		{map[string]any{"vnet": "labnet", "subnet": "10.0.1.0/24", "gateway": "10.9.9.9"}, "not an address inside"},
		{map[string]any{"vnet": "labnet", "subnet": "10.0.1.0/24", "dhcp_ranges": []any{"10.0.1.200-10.0.1.100"}}, "ends before it starts"},
		{map[string]any{"vnet": "nonet", "subnet": "10.0.1.0/24"}, `there is no vnet "nonet"`},
	} {
		if msg := s.CallErr(t, "sdn_subnet_create", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("sdn_subnet_create %v = %q, want %q", c.args, msg, c.says)
		}
	}

	changed := s.Call(t, "sdn_subnet_update", map[string]any{"vnet": "labnet", "subnet": "10.0.0.0/24", "dhcp_ranges": []any{"10.0.0.100-10.0.0.199"}, "settings": map[string]any{"snat": "0"}})
	if sent := sentAs(p.Last("PUT /cluster/sdn/vnets/labnet/subnets/lab-10.0.0.0-24"), "snat", "dhcp-range", "digest"); sent["snat"] != `"0"` || sent["dhcp-range"] != "" || sent["digest"] != `"s1"` {
		t.Errorf("sdn_subnet_update sent %v", sent)
	}
	if changes := acctest.Strs(t, changed["changes"], "changes"); !slices.Equal(changes, []string{"set snat from 1 to 0"}) {
		t.Errorf("sdn_subnet_update changes = %v", changes)
	}

	if msg := s.CallErr(t, "sdn_zone_delete", map[string]any{"zone": "lab", "confirm": true}); !strings.Contains(msg, "holds the vnets labnet") {
		t.Errorf("a zone with a vnet = %q", msg)
	}
	if msg := s.CallErr(t, "sdn_vnet_delete", map[string]any{"vnet": "labnet", "confirm": true}); !strings.Contains(msg, "has the subnets 10.0.0.0/24") {
		t.Errorf("a vnet with a subnet = %q", msg)
	}
	if got := s.Call(t, "sdn_subnet_delete", map[string]any{"vnet": "labnet", "subnet": "10.0.0.0/24", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("sdn_subnet_delete = %v", got)
	}
	if got := s.Call(t, "sdn_zone_delete", map[string]any{"zone": "tagged", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("sdn_zone_delete = %v", got)
	}
}

// The network's parts are refused what PVE would refuse, left alone when already as asked, and neither made nor removed on a dry run or without
// confirm. Nothing waiting is nothing applied.
func TestTheNetworksPartsAreRefusedLeftAloneOrOnlyDescribed(t *testing.T) {
	t.Parallel()

	p := sdnCluster(t)
	p.Answer("GET /cluster/sdn/vnets", `[{"vnet":"labnet","zone":"lab","type":"vnet"},{"vnet":"spare","zone":"lab","type":"vnet"}]`)
	p.Answer("GET /cluster/sdn/vnets/labnet", `{"vnet":"labnet","zone":"lab","type":"vnet","alias":"the lab","digest":"v1"}`)
	p.Answer("GET /cluster/sdn/vnets/spare/subnets", `[]`)
	p.Fail("GET /cluster/sdn/zones/nozone", 400, "Parameter verification failed.; zone: could not find zone 'nozone'")
	p.Fail("GET /cluster/sdn/zones/new2", 400, "Parameter verification failed.; zone: could not find zone 'new2'")
	for _, call := range []string{"GET /cluster/sdn/vnets/web3", "GET /cluster/sdn/vnets/nonet", "GET /cluster/sdn/vnets/labnet/subnets/lab-10.0.2.0-24"} {
		p.Fail(call, 500, "sdn object does not exist")
	}
	s := session(t, p, everything)

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"sdn_zone_create", map[string]any{"zone": "new2", "type": ""}, "type is required"},
		{"sdn_zone_create", map[string]any{"zone": "new2", "type": "vlan", "bridge": "vmbr0", "settings": map[string]any{"bridge": "vmbr1"}}, "bridge is given in settings and by its own argument"},
		{"sdn_zone_update", map[string]any{"zone": "lab"}, "give settings to set or remove to take away"},
		{"sdn_zone_update", map[string]any{"zone": "nozone", "settings": map[string]any{"mtu": "1400"}}, "there is no zone nozone"},
		{"sdn_zone_delete", map[string]any{"zone": "nozone"}, `there is no zone "nozone"`},
		{"sdn_vnet_create", map[string]any{"vnet": "Web", "zone": "lab"}, "not a vnet name PVE takes"},
		{"sdn_vnet_create", map[string]any{"vnet": "web3", "zone": "nozone"}, `there is no zone "nozone": sdn_zone_create makes one`},
		{"sdn_vnet_create", map[string]any{"vnet": "web3", "zone": "lab", "settings": map[string]any{"digest": "x"}}, "settings holds digest"},
		{"sdn_subnet_create", map[string]any{"vnet": "labnet", "subnet": "10.0.2.0"}, `subnet "10.0.2.0" is not addresses written as CIDR`},
		{"sdn_subnet_create", map[string]any{"vnet": "labnet", "subnet": "10.0.2.0/24", "dhcp_ranges": []any{"10.0.2.100"}}, "is not two addresses, first-last"},
		{"sdn_subnet_create", map[string]any{"vnet": "labnet", "subnet": "10.0.2.0/24", "dhcp_ranges": []any{"10.0.3.1-10.0.3.9"}}, "is not inside 10.0.2.0/24"},
		{"sdn_subnet_create", map[string]any{"vnet": "labnet", "subnet": "10.0.2.0/24", "settings": map[string]any{"": "x"}}, "a setting with no name"},
		{"sdn_subnet_update", map[string]any{"vnet": "labnet", "subnet": "10.0.2.0/24", "dhcp_ranges": []any{"10.0.2.300-10.0.2.9"}}, "is not two addresses"},
		{"sdn_subnet_delete", map[string]any{"vnet": "labnet", "subnet": "10.0.2.0/24"}, "the vnet labnet has no subnet 10.0.2.0/24"},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"sdn_vnet_create", map[string]any{"vnet": "labnet", "zone": "lab"}, "nothing needed doing: the vnet labnet is already there, in the zone lab"},
		{"sdn_vnet_update", map[string]any{"vnet": "labnet", "settings": map[string]any{"alias": "the lab"}}, "nothing needed doing: the vnet labnet is already as asked"},
		{"sdn_subnet_create", map[string]any{"vnet": "labnet", "subnet": "10.0.0.0/24"}, "nothing needed doing: labnet already has the subnet 10.0.0.0/24"},
		{"sdn_zone_delete", map[string]any{"zone": "tagged"}, "nothing was removed: confirm removes it"},
		{"sdn_vnet_delete", map[string]any{"vnet": "spare"}, "nothing was removed: confirm removes it"},
		{"sdn_subnet_delete", map[string]any{"vnet": "labnet", "subnet": "10.0.0.0/24"}, "nothing was removed: confirm removes it"},
	} {
		if got := s.Call(t, c.tool, c.args); !strings.Contains(acctest.Str(got["note"]), c.says) {
			t.Errorf("%s %v = %v, want %q", c.tool, c.args, got, c.says)
		}
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		said string
	}{
		{"sdn_zone_create", map[string]any{"zone": "new2", "type": "vxlan", "mtu": 1450, "dry_run": true}, "mtu=1450"},
		{"sdn_zone_update", map[string]any{"zone": "tagged", "settings": map[string]any{"mtu": "1400"}, "dry_run": true}, "set mtu to 1400"},
		{"sdn_vnet_create", map[string]any{"vnet": "web3", "zone": "tagged", "alias": "web", "vlan_aware": true, "dry_run": true}, "vlanaware=1"},
		{"sdn_subnet_create", map[string]any{"vnet": "labnet", "subnet": "10.0.2.0/24", "snat": true, "dry_run": true}, "snat=1"},
	} {
		got := s.Call(t, c.tool, c.args)
		if said := strings.Join(acctest.Strs(t, got["changes"], "changes"), " "); !strings.Contains(said, c.said) {
			t.Errorf("%s's dry run = %v, want %q in what it says", c.tool, got, c.said)
		}
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}

	p.Answer("DELETE /cluster/sdn/vnets/spare", `null`)
	if got := s.Call(t, "sdn_vnet_delete", map[string]any{"vnet": "spare", "confirm": true}); !acctest.BoolOf(got["removed"]) || got["note"] != "it goes from the nodes once sdn_apply" {
		t.Errorf("sdn_vnet_delete = %v", got)
	}

	p.Answer("GET /cluster/sdn/zones", `[{"zone":"lab","type":"simple"}]`)
	p.Answer("GET /cluster/sdn/vnets", `[]`)
	p.AnswerWhen("GET /cluster/sdn/vnets", "pending", "1", `[]`)
	if got := s.Call(t, "sdn_apply", nil); !strings.Contains(acctest.Str(got["note"]), "nothing needed doing: every change to the network is on the nodes already") {
		t.Errorf("sdn_apply with nothing waiting = %v", got)
	}
}

// High availability is refused what PVE would refuse, left alone when already as asked, and only described on a dry run; it says when the cluster is
// not quorate, and leaves it disarmed when it is.
func TestHighAvailabilityIsRefusedLeftAloneOrOnlyDescribed(t *testing.T) {
	t.Parallel()

	p := haCluster(t)
	p.Answer("GET /cluster/ha/resources/vm:100", `{"sid":"vm:100","type":"vm","state":"started","max_restart":2,"digest":"d1"}`)
	p.Answer("GET /cluster/ha/rules/keep-web", `{"rule":"keep-web","type":"node-affinity","resources":"vm:100","nodes":"pve1:2,pve2","strict":0,"digest":"r1"}`)
	s := session(t, p, everything)

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"ha_resource_add", map[string]any{"guest": "spare", "max_restart": 11}, "max_restart is from 0 to 10, not 11"},
		{"ha_resource_update", map[string]any{"guest": "spare", "state": "stopped"}, "high availability does not look after 102 (spare)"},
		{"ha_resource_remove", map[string]any{"guest": "spare"}, "high availability does not look after 102 (spare)"},
		{"ha_rule_create", map[string]any{"rule": "pinned", "type": "pin", "guests": []any{"web"}}, `type is node-affinity or resource-affinity, not "pin"`},
		{"ha_rule_create", map[string]any{"rule": "pinned", "type": "node-affinity", "nodes": []any{"pve1"}}, "guests is required"},
		{"ha_rule_create", map[string]any{"rule": "pinned", "type": "node-affinity", "guests": []any{"web"}, "nodes": []any{"pve1:high"}}, `pve1's priority "high" is not a whole number`},
		{"ha_rule_create", map[string]any{"rule": "pinned", "type": "resource-affinity", "guests": []any{"web", "db"}, "affinity": "maybe"}, `affinity is positive or negative, not "maybe"`},
		{"ha_rule_update", map[string]any{"rule": "nope", "strict": true}, `there is no rule "nope": there are keep-web`},
		{"ha_disarm", map[string]any{"resource_mode": "drop"}, `resource_mode is freeze or ignore, not "drop"`},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"ha_resource_update", map[string]any{"guest": "web", "state": "started", "max_restart": 2}, "nothing needed doing: high availability already looks after 100 (web) as asked"},
		{"ha_rule_create", map[string]any{"rule": "keep-web", "type": "node-affinity", "guests": []any{"web"}, "nodes": []any{"pve1:2", "pve2"}}, "nothing needed doing: the rule keep-web is already there"},
		{"ha_rule_update", map[string]any{"rule": "keep-web", "strict": false}, "nothing needed doing: the rule keep-web is already as asked"},
	} {
		if got := s.Call(t, c.tool, c.args); !strings.Contains(acctest.Str(got["note"]), c.says) {
			t.Errorf("%s %v = %v, want %q", c.tool, c.args, got, c.says)
		}
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		said string
	}{
		{"ha_resource_add", map[string]any{"guest": "spare", "failback": true, "comment": "the spare", "dry_run": true}, "102 (spare)"},
		{"ha_resource_update", map[string]any{"guest": "web", "comment": "the web server", "dry_run": true}, "comment"},
		{"ha_rule_create", map[string]any{"rule": "apart", "type": "resource-affinity", "guests": []any{"web", "db"}, "affinity": "negative", "enabled": false, "comment": " ", "dry_run": true}, "apart"},
		{"ha_rule_update", map[string]any{"rule": "keep-web", "enabled": false, "comment": "pin it", "dry_run": true}, "disable"},
		{"ha_disarm", map[string]any{"resource_mode": "ignore", "dry_run": true}, "disarm"},
	} {
		got := s.Call(t, c.tool, c.args)
		if said := strings.Join(acctest.Strs(t, got["changes"], "changes"), " "); !strings.Contains(said, c.said) {
			t.Errorf("%s's dry run = %v, want %q in what it says", c.tool, got, c.said)
		}
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}

	p.Answer("GET /cluster/ha/status/current", `[{"id":"quorum","type":"quorum","node":"pve1","status":"No quorum on node 'pve1'!","quorate":0},{"id":"fencing","type":"fencing","node":"pve1","status":"disarmed","armed-state":"disarmed"}]`)
	if got := s.Call(t, "ha_status", nil); acctest.Str(got["note"]) != "the cluster is not quorate, and high availability does nothing until it is" {
		t.Errorf("ha_status of a cluster not quorate = %v", got)
	}
	if got := s.Call(t, "ha_disarm", nil); !strings.Contains(acctest.Str(got["note"]), "nothing needed doing: high availability is disarmed already") {
		t.Errorf("disarming what is disarmed = %v", got)
	}
}

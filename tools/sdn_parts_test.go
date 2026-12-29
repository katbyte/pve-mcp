package tools

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// sdnPartsCluster is the canned network with a controller waiting to be applied, PVE's IPAM and a NetBox one, a fabric with one node, a prefix list
// and a route map.
func sdnPartsCluster(t *testing.T) *pvetest.Server {
	t.Helper()

	p := sdnCluster(t)
	p.Answer("GET /cluster/sdn/controllers", `[{"controller":"evpn1","type":"evpn","state":"new","pending":{"asn":65000,"peers":"192.0.2.11,192.0.2.12"}}]`)
	p.Answer("GET /cluster/sdn/controllers/evpn1", `{"controller":"evpn1","type":"evpn","asn":65000,"peers":"192.0.2.11,192.0.2.12","digest":"c1"}`)
	p.Answer("GET /cluster/sdn/ipams", `[{"ipam":"nb","type":"netbox","url":"https://ipam.example.net/api","token":"hidden"},{"ipam":"pve","type":"pve"}]`)
	p.Answer("GET /cluster/sdn/fabrics/all", `{"fabrics":[{"id":"fab1","protocol":"openfabric","ip_prefix":"10.250.0.0/24","digest":"f1"}],
		"nodes":[{"fabric_id":"fab1","node_id":"pve1","protocol":"openfabric","state":"new","pending":{"fabric_id":"fab1","node_id":"pve1","protocol":"openfabric","ip":"10.250.0.1","interfaces":["name=enp0s4"]}}]}`)
	p.Answer("GET /cluster/sdn/fabrics/fabric/fab1", `{"id":"fab1","protocol":"openfabric","ip_prefix":"10.250.0.0/24","digest":"f1"}`)
	p.Answer("GET /cluster/sdn/fabrics/node/fab1/pve1", `{"fabric_id":"fab1","node_id":"pve1","protocol":"openfabric","ip":"10.250.0.1","interfaces":["name=enp0s4"],"digest":"n1"}`)
	p.Answer("GET /cluster/sdn/prefix-lists", `[{"id":"lab","type":"prefix-list","state":"new","pending":{"id":"lab","entries":["action=permit,prefix=10.0.0.0/8,seq=10","action=deny,prefix=0.0.0.0/0,le=32,seq=20"]}}]`)
	p.Answer("GET /cluster/sdn/route-maps/entries", `[{"route-map-id":"rm1","order":10,"type":"route-map-entry","action":"permit","match":["key=ip-address-prefix-list,value=lab"],"set":["key=local-preference,value=200"]},
		{"route-map-id":"rm1","order":20,"type":"route-map-entry","state":"new","pending":{"action":"deny"}}]`)
	for _, call := range []string{
		"POST /cluster/sdn/controllers", "PUT /cluster/sdn/controllers/evpn1", "DELETE /cluster/sdn/controllers/evpn1", "POST /cluster/sdn/ipams", "PUT /cluster/sdn/fabrics/fabric/fab1",
		"DELETE /cluster/sdn/fabrics/fabric/fab1", "POST /cluster/sdn/fabrics/node/fab1", "PUT /cluster/sdn/fabrics/node/fab1/pve1", "DELETE /cluster/sdn/fabrics/node/fab1/pve1",
		"POST /cluster/sdn/prefix-lists", "PUT /cluster/sdn/prefix-lists/lab", "DELETE /cluster/sdn/prefix-lists/lab", "POST /cluster/sdn/route-maps/entries",
		"PUT /cluster/sdn/route-maps/entries/rm1/entry/10", "DELETE /cluster/sdn/route-maps/entries/rm1/entry/10", "DELETE /cluster/sdn/route-maps/entries/rm1/entry/20",
	} {
		p.Answer(call, `null`)
	}

	return p
}

// The parts beside the zones are listed as they are to be, with what waits, and the secret of an IPAM never shown.
func TestTheNetworksOtherPartsAreListed(t *testing.T) {
	t.Parallel()

	s := session(t, sdnPartsCluster(t), writes)
	listed := s.Call(t, "sdn_list", nil)

	controller := acctest.Rows(t, listed["controllers"], "controllers")[0]
	if settings := acctest.Object(t, controller["settings"], "settings"); controller["id"] != "evpn1" || controller["type"] != "evpn" || controller["state"] != "new" || settings["asn"] != "65000" {
		t.Errorf("controller = %v", controller)
	}
	ipams := acctest.Rows(t, listed["ipams"], "ipams")
	if len(ipams) != 2 || ipams[0]["id"] != "nb" || acctest.Object(t, ipams[0]["settings"], "settings")["token"] != nil {
		t.Errorf("ipams = %v", ipams)
	}
	fabric := acctest.Rows(t, listed["fabrics"], "fabrics")[0]
	node := acctest.Rows(t, fabric["nodes"], "nodes")[0]
	if fabric["type"] != "openfabric" || node["node"] != "pve1" || acctest.Object(t, node["settings"], "settings")["interfaces"] != "name=enp0s4" {
		t.Errorf("fabric = %v", fabric)
	}
	if list := acctest.Rows(t, listed["prefix_lists"], "prefix_lists")[0]; len(acctest.Strs(t, list["entries"], "entries")) != 2 {
		t.Errorf("prefix list = %v", list)
	}
	routeMap := acctest.Rows(t, listed["route_maps"], "route_maps")[0]
	entries := acctest.Rows(t, routeMap["entries"], "entries")
	if len(entries) != 2 || acctest.Object(t, entries[0]["settings"], "settings")["match"] != "key=ip-address-prefix-list,value=lab" || entries[1]["state"] != "new" {
		t.Errorf("route map = %v", routeMap)
	}

	want := []string{"the zone lab (new)", "the vnet labnet (new)", "the subnet 10.0.0.0/24 of labnet (new)", "the controller evpn1 (new)", "pve1 in the fabric fab1 (new)", "the prefix list lab (new)", "the entry 20 of the route map rm1 (new)"}
	if waits := acctest.Strs(t, listed["waiting"], "waiting"); !slices.Equal(waits, want) {
		t.Errorf("waiting = %v", waits)
	}
}

// A controller, an IPAM and a fabric are made by PVE's names, an IPAM's token from a file, left alone when there already, changed by what differs,
// and removed only on confirm.
func TestTheNetworksOtherPartsAreMadeChangedAndRemoved(t *testing.T) {
	t.Parallel()

	p := sdnPartsCluster(t)
	s := session(t, p, everything)

	made := s.Call(t, "sdn_controller_create", map[string]any{"id": "bgp1", "type": "bgp", "settings": map[string]any{"node": "pve1", "asn": "65001", "peers": "192.0.2.1"}})
	if sent := sentAs(p.Last("POST /cluster/sdn/controllers"), "controller", "type", "node"); sent["controller"] != `"bgp1"` || sent["type"] != `"bgp"` || sent["node"] != `"pve1"` || !strings.Contains(acctest.Str(made["note"]), "sdn_apply") {
		t.Errorf("sdn_controller_create sent %v, answered %v", sent, made)
	}
	if again := s.Call(t, "sdn_controller_create", map[string]any{"id": "evpn1", "type": "evpn"}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") {
		t.Errorf("a controller there already = %v", again)
	}
	if msg := s.CallErr(t, "sdn_controller_create", map[string]any{"id": "bgp2", "type": "bgp", "secret_file": "/nowhere"}); !strings.Contains(msg, "holds no secret") {
		t.Errorf("a secret for a controller = %q", msg)
	}

	s.Call(t, "sdn_ipam_create", map[string]any{"id": "nb2", "type": "netbox", "settings": map[string]any{"url": "https://ipam.example.net/api"}, "secret_file": secretIn(t, "s3cret")})
	if sent := p.Last("POST /cluster/sdn/ipams"); sent.Sent("token") != `"s3cret"` || sent.Sent("ipam") != `"nb2"` {
		t.Errorf("sdn_ipam_create sent %v", sent.Body)
	}

	changed := s.Call(t, "sdn_controller_update", map[string]any{"id": "evpn1", "settings": map[string]any{"asn": "65000", "peers": "192.0.2.11"}})
	if sent := sentAs(p.Last("PUT /cluster/sdn/controllers/evpn1"), "asn", "peers", "digest"); sent["asn"] != "" || sent["peers"] != `"192.0.2.11"` || sent["digest"] != `"c1"` || len(acctest.Strs(t, changed["changes"], "changes")) != 1 {
		t.Errorf("sdn_controller_update sent %v, answered %v", sent, changed)
	}
	// a fabric is changed with its protocol named, as PVE needs
	s.Call(t, "sdn_fabric_update", map[string]any{"id": "fab1", "settings": map[string]any{"ip_prefix": "10.251.0.0/24"}})
	if sent := sentAs(p.Last("PUT /cluster/sdn/fabrics/fabric/fab1"), "ip_prefix", "protocol"); sent["ip_prefix"] != `"10.251.0.0/24"` || sent["protocol"] != `"openfabric"` {
		t.Errorf("sdn_fabric_update sent %v", sent)
	}
	if msg := s.CallErr(t, "sdn_fabric_update", map[string]any{"id": "fab9", "settings": map[string]any{"area": "0"}}); !strings.Contains(msg, `no fabric "fab9"`) {
		t.Errorf("a fabric not there = %q", msg)
	}

	if dry := s.Call(t, "sdn_fabric_delete", map[string]any{"id": "fab1"}); !strings.Contains(strings.Join(acctest.Strs(t, dry["would_go"], "would_go"), " "), "its 1 nodes") || len(p.Requests("DELETE /cluster/sdn/fabrics/fabric/fab1")) != 0 {
		t.Errorf("a delete without confirm = %v", dry)
	}
	if gone := s.Call(t, "sdn_controller_delete", map[string]any{"id": "evpn1", "confirm": true}); len(p.Requests("DELETE /cluster/sdn/controllers/evpn1")) != 1 || !strings.Contains(acctest.Str(gone["note"]), "sdn_apply") {
		t.Errorf("sdn_controller_delete = %v", gone)
	}
}

// A node is added to a fabric with its protocol, changed by what differs, and taken out only on confirm.
func TestAFabricsNodesAreAddedChangedAndTakenOut(t *testing.T) {
	t.Parallel()

	p := sdnPartsCluster(t)
	s := session(t, p, everything)

	s.Call(t, "sdn_fabric_node_set", map[string]any{"fabric": "fab1", "node": "pve2", "ip": "10.250.0.2", "interfaces": []any{"name=enp0s4", "name=enp0s5"}})
	if sent := sentAs(p.Last("POST /cluster/sdn/fabrics/node/fab1"), "node_id", "protocol", "ip", "interfaces"); sent["node_id"] != `"pve2"` || sent["protocol"] != `"openfabric"` || sent["interfaces"] != `["name=enp0s4","name=enp0s5"]` {
		t.Errorf("adding a node sent %v", sent)
	}

	s.Call(t, "sdn_fabric_node_set", map[string]any{"fabric": "fab1", "node": "pve1", "ip": "10.250.0.9", "interfaces": []any{"name=enp0s4"}})
	if sent := sentAs(p.Last("PUT /cluster/sdn/fabrics/node/fab1/pve1"), "ip", "interfaces", "protocol", "digest"); sent["ip"] != `"10.250.0.9"` || sent["interfaces"] != "" || sent["protocol"] != `"openfabric"` || sent["digest"] != `"n1"` {
		t.Errorf("changing a node sent %v", sent)
	}
	if same := s.Call(t, "sdn_fabric_node_set", map[string]any{"fabric": "fab1", "node": "pve1", "ip": "10.250.0.1"}); !strings.Contains(acctest.Str(same["note"]), "nothing needed doing") {
		t.Errorf("a node as asked = %v", same)
	}

	if msg := s.CallErr(t, "sdn_fabric_node_delete", map[string]any{"fabric": "fab1", "node": "pve9", "confirm": true}); !strings.Contains(msg, "it has pve1") {
		t.Errorf("a node not in the fabric = %q", msg)
	}
	s.Call(t, "sdn_fabric_node_delete", map[string]any{"fabric": "fab1", "node": "pve1", "confirm": true})
	if len(p.Requests("DELETE /cluster/sdn/fabrics/node/fab1/pve1")) != 1 {
		t.Error("sdn_fabric_node_delete removed nothing")
	}
}

// A prefix list is given its entries whole, each placed ten after the one before unless placed, with what is added and taken away said; a route
// map's entry becomes the one given.
func TestPrefixListsAndRouteMapsAreSetAndRemoved(t *testing.T) {
	t.Parallel()

	p := sdnPartsCluster(t)
	s := session(t, p, everything)

	s.Call(t, "sdn_prefix_list_set", map[string]any{"id": "out", "entries": []any{map[string]any{"action": "permit", "prefix": "192.0.2.0/24"}, map[string]any{"action": "deny", "prefix": "0.0.0.0/0", "le": 32}}})
	if sent := p.Last("POST /cluster/sdn/prefix-lists").Sent("entries"); sent != `["action=permit,prefix=192.0.2.0/24,seq=10","action=deny,prefix=0.0.0.0/0,le=32,seq=20"]` {
		t.Errorf("a new prefix list sent %s", sent)
	}

	changed := s.Call(t, "sdn_prefix_list_set", map[string]any{"id": "lab", "entries": []any{map[string]any{"action": "permit", "prefix": "10.0.0.0/8"}, map[string]any{"action": "permit", "prefix": "172.16.0.0/12", "seq": 30}}})
	if got := acctest.Strs(t, changed["changes"], "changes"); !slices.Equal(got, []string{"took away the entry action=deny,prefix=0.0.0.0/0,le=32,seq=20", "added the entry action=permit,prefix=172.16.0.0/12,seq=30"}) {
		t.Errorf("changes = %v", got)
	}
	s.Call(t, "sdn_prefix_list_set", map[string]any{"id": "lab", "entries": []any{}})
	if sent := p.Last("PUT /cluster/sdn/prefix-lists/lab").Sent("delete"); sent != `["entries"]` {
		t.Errorf("emptying a prefix list sent delete %s", sent)
	}
	for in, want := range map[string]string{`[{"action":"allow","prefix":"10.0.0.0/8"}]`: "not permit or deny", `[{"action":"permit","prefix":"10.0.0.0"}]`: "not addresses", `[{"action":"permit","prefix":"10.0.0.0/8","seq":10},{"action":"deny","prefix":"0.0.0.0/0","seq":10}]`: "the place 10"} {
		var entries []any
		if err := json.Unmarshal([]byte(in), &entries); err != nil {
			t.Fatal(err)
		}
		if msg := s.CallErr(t, "sdn_prefix_list_set", map[string]any{"id": "lab", "entries": entries}); !strings.Contains(msg, want) {
			t.Errorf("entries %s = %q", in, msg)
		}
	}

	// the entry becomes the one given, so its set, not given, is taken away
	s.Call(t, "sdn_route_map_set", map[string]any{"route_map": "rm1", "order": 10, "action": "permit", "match": []any{"key=ip-address-prefix-list,value=lab"}})
	if sent := sentAs(p.Last("PUT /cluster/sdn/route-maps/entries/rm1/entry/10"), "delete", "action", "match"); sent["delete"] != `["set"]` || sent["action"] != "" || sent["match"] != "" {
		t.Errorf("changing an entry sent %v", sent)
	}
	s.Call(t, "sdn_route_map_set", map[string]any{"route_map": "rm2", "order": 10, "action": "deny"})
	if sent := sentAs(p.Last("POST /cluster/sdn/route-maps/entries"), "route-map-id", "order", "action"); sent["route-map-id"] != `"rm2"` || sent["order"] != "10" || sent["action"] != `"deny"` {
		t.Errorf("a new route map sent %v", sent)
	}

	s.Call(t, "sdn_route_map_delete", map[string]any{"route_map": "rm1", "confirm": true})
	if len(p.Requests("DELETE /cluster/sdn/route-maps/entries/rm1/entry/10")) != 1 || len(p.Requests("DELETE /cluster/sdn/route-maps/entries/rm1/entry/20")) != 1 {
		t.Error("removing a route map left an entry")
	}
	s.Call(t, "sdn_prefix_list_delete", map[string]any{"id": "lab", "confirm": true})
	if len(p.Requests("DELETE /cluster/sdn/prefix-lists/lab")) != 1 {
		t.Error("sdn_prefix_list_delete removed nothing")
	}
}

// An address is held for a card on a zone that hands addresses out, moved from another card by freeing it first, and freed; a gateway or one
// handed to a guest is refused.
func TestFixedAddressesAreHeldMovedAndFreed(t *testing.T) {
	t.Parallel()

	p := sdnCluster(t)
	p.Answer("GET /cluster/sdn/ipams/pve/status", `[{"vnet":"labnet","zone":"lab","subnet":"10.0.0.0/24","ip":"10.0.0.1","gateway":1},
		{"vnet":"labnet","zone":"lab","subnet":"10.0.0.0/24","ip":"10.0.0.100","mac":"bc:24:11:00:00:01","vmid":100,"hostname":"web"},
		{"vnet":"labnet","zone":"lab","subnet":"10.0.0.0/24","ip":"10.0.0.50","mac":"BC:24:11:00:00:02"}]`)
	for _, call := range []string{"POST /cluster/sdn/vnets/labnet/ips", "DELETE /cluster/sdn/vnets/labnet/ips"} {
		p.Answer(call, `null`)
	}
	// what is on the nodes; newnet waits to be applied, so is in neither list
	p.Answer("GET /cluster/sdn/vnets", `[{"vnet":"labnet","zone":"lab","type":"vnet"},{"vnet":"vlannet","zone":"tagged","type":"vnet"},{"vnet":"newnet","zone":"lab","type":"vnet"}]`)
	p.AnswerWhen("GET /cluster/sdn/vnets", "running", "1", `[{"vnet":"labnet","zone":"lab","type":"vnet"},{"vnet":"vlannet","zone":"tagged","type":"vnet"}]`)
	p.AnswerWhen("GET /cluster/sdn/vnets/labnet/subnets", "running", "1", `[{"subnet":"lab-10.0.0.0-24","cidr":"10.0.0.0/24","vnet":"labnet","type":"subnet"}]`)
	s := session(t, p, everything)

	listed := acctest.Rows(t, s.Call(t, "sdn_ip_list", nil)["addresses"], "addresses")
	if len(listed) != 3 || listed[0]["ip"] != "10.0.0.1" || listed[1]["ip"] != "10.0.0.50" || listed[2]["mac"] != "BC:24:11:00:00:01" {
		t.Errorf("sdn_ip_list = %v", listed)
	}

	s.Call(t, "sdn_ip_set", map[string]any{"vnet": "labnet", "ip": "10.0.0.60", "mac": "bc:24:11:00:00:03"})
	if sent := sentAs(p.Last("POST /cluster/sdn/vnets/labnet/ips"), "ip", "mac"); sent["ip"] != `"10.0.0.60"` || sent["mac"] != `"BC:24:11:00:00:03"` || len(p.Requests("DELETE /cluster/sdn/vnets/labnet/ips")) != 0 {
		t.Errorf("holding an address sent %v", sent)
	}
	moved := s.Call(t, "sdn_ip_set", map[string]any{"vnet": "labnet", "ip": "10.0.0.50", "mac": "BC:24:11:00:00:04"})
	if freed := p.Last("DELETE /cluster/sdn/vnets/labnet/ips").Query; freed.Get("mac") != "BC:24:11:00:00:02" || !strings.Contains(acctest.Strs(t, moved["changes"], "changes")[0], "from BC:24:11:00:00:02 to BC:24:11:00:00:04") {
		t.Errorf("moving an address freed %v, answered %v", freed, moved)
	}
	if same := s.Call(t, "sdn_ip_set", map[string]any{"vnet": "labnet", "ip": "10.0.0.50", "mac": "bc:24:11:00:00:02"}); !strings.Contains(acctest.Str(same["note"]), "nothing needed doing") {
		t.Errorf("an address held already = %v", same)
	}

	for in, want := range map[string]string{
		"10.0.0.1":   "is the gateway",
		"10.0.0.100": "handed to guest 100",
	} {
		if msg := s.CallErr(t, "sdn_ip_set", map[string]any{"vnet": "labnet", "ip": in, "mac": "BC:24:11:00:00:09"}); !strings.Contains(msg, want) {
			t.Errorf("holding %s = %q", in, msg)
		}
	}
	if msg := s.CallErr(t, "sdn_ip_set", map[string]any{"vnet": "vlannet", "ip": "10.0.1.5", "mac": "BC:24:11:00:00:09"}); !strings.Contains(msg, "hands out no addresses by DHCP") {
		t.Errorf("a zone without DHCP = %q", msg)
	}
	if msg := s.CallErr(t, "sdn_ip_set", map[string]any{"vnet": "labnet", "ip": "10.0.0.61", "mac": "BC:24:11:00:00"}); !strings.Contains(msg, "not a MAC address") {
		t.Errorf("a bad MAC = %q", msg)
	}
	for vnet, ip := range map[string]string{"labnet": "10.0.5.5", "newnet": "10.0.6.5"} {
		if msg := s.CallErr(t, "sdn_ip_set", map[string]any{"vnet": vnet, "ip": ip, "mac": "BC:24:11:00:00:09"}); !strings.Contains(msg, "no subnet of "+vnet+" on the nodes holds "+ip) {
			t.Errorf("an address in no applied subnet of %s = %q", vnet, msg)
		}
	}

	if dry := s.Call(t, "sdn_ip_delete", map[string]any{"vnet": "labnet", "ip": "10.0.0.100"}); !strings.Contains(acctest.Strs(t, dry["would_go"], "would_go")[0], "guest 100's card") {
		t.Errorf("freeing without confirm = %v", dry)
	}
	s.Call(t, "sdn_ip_delete", map[string]any{"vnet": "labnet", "ip": "10.0.0.100", "confirm": true})
	if freed := p.Last("DELETE /cluster/sdn/vnets/labnet/ips").Query; freed.Get("ip") != "10.0.0.100" || freed.Get("mac") != "BC:24:11:00:00:01" {
		t.Errorf("sdn_ip_delete sent %v", freed)
	}
	if msg := s.CallErr(t, "sdn_ip_delete", map[string]any{"vnet": "labnet", "ip": "10.0.0.1", "confirm": true}); !strings.Contains(msg, "goes only with the subnet") {
		t.Errorf("freeing a gateway = %q", msg)
	}
}

// What waits is thrown away only on confirm, and a lock left behind is freed.
func TestTheNetworksChangesAreThrownAwayAndItsLockFreed(t *testing.T) {
	t.Parallel()

	p := sdnPartsCluster(t)
	p.Answer("POST /cluster/sdn/rollback", `null`)
	p.Answer("DELETE /cluster/sdn/lock", `null`)
	s := session(t, p, everything)

	if dry := s.Call(t, "sdn_rollback", nil); len(acctest.Strs(t, dry["would_go"], "would_go")) != 7 || len(p.Requests("POST /cluster/sdn/rollback")) != 0 {
		t.Errorf("a rollback without confirm = %v", dry)
	}
	s.Call(t, "sdn_rollback", map[string]any{"confirm": true})
	if len(p.Requests("POST /cluster/sdn/rollback")) != 1 {
		t.Error("sdn_rollback threw nothing away")
	}

	if dry := s.Call(t, "sdn_unlock", map[string]any{"dry_run": true}); len(acctest.Strs(t, dry["changes"], "changes")) != 1 || len(p.Requests("DELETE /cluster/sdn/lock")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}
	s.Call(t, "sdn_unlock", nil)
	if len(p.Requests("POST /cluster/sdn/lock")) != 0 || p.Last("DELETE /cluster/sdn/lock").Query.Get("force") != "1" {
		t.Errorf("sdn_unlock sent %v", p.Last("DELETE /cluster/sdn/lock").Query)
	}
}

// How the network is on a node is read: its zones, a zone's vnets and bridges, and an EVPN zone's routes only where PVE has them.
func TestTheNetworkIsReadOnANode(t *testing.T) {
	t.Parallel()

	p := sdnCluster(t)
	p.Answer("GET /nodes/pve1/sdn/zones", `[{"zone":"lab","status":"available"}]`)
	p.Answer("GET /nodes/pve1/sdn/zones/lab/content", `[{"vnet":"labnet","status":"available"}]`)
	p.Answer("GET /nodes/pve1/sdn/zones/lab/bridges", `[{"name":"labnet","vlan_filtering":"0","ports":[]}]`)
	p.Fail("GET /nodes/pve1/sdn/zones/lab/ip-vrf", 500, "zone lab is not an EVPN zone")
	p.Fail("GET /nodes/pve1/sdn/vnets/labnet/mac-vrf", 500, "zone lab is not an EVPN zone")
	p.Answer("GET /nodes/pve1/sdn/fabrics/fab1/interfaces", `[{"name":"enp0s4","state":"up"}]`)
	p.Answer("GET /nodes/pve1/sdn/fabrics/fab1/neighbors", `[]`)
	p.Answer("GET /nodes/pve1/sdn/fabrics/fab1/routes", `[]`)
	s := session(t, p, writes)

	got := s.Call(t, "sdn_status", map[string]any{"zone": "lab", "vnet": "labnet", "fabric": "fab1"})
	if got["node"] != "pve1" || len(acctest.Rows(t, got["zones"], "zones")) != 1 || len(acctest.Rows(t, got["bridges"], "bridges")) != 1 || got["zone_routes"] != nil || got["macs"] != nil {
		t.Errorf("sdn_status = %v", got)
	}
	if !strings.Contains(acctest.Str(got["note"]), "not in an EVPN zone") || len(acctest.Rows(t, got["interfaces"], "interfaces")) != 1 {
		t.Errorf("sdn_status = %v", got)
	}
}

// A vnet's firewall is read and changed as any other, with no aliases or IP sets of its own.
func TestAVnetsFirewallIsReadAndChanged(t *testing.T) {
	t.Parallel()

	p := sdnCluster(t)
	p.Answer("GET /cluster/sdn/vnets/labnet/firewall/rules", `[{"pos":0,"type":"forward","action":"ACCEPT","proto":"tcp","dport":"22","enable":1}]`)
	p.Answer("GET /cluster/sdn/vnets/labnet/firewall/options", `{"enable":0,"policy_forward":"ACCEPT","digest":"o1"}`)
	p.Answer("PUT /cluster/sdn/vnets/labnet/firewall/options", `null`)
	s := session(t, p, everything)

	got := s.Call(t, "firewall_get", map[string]any{"vnet": "labnet"})
	if got["firewall"] != "the vnet labnet's firewall" || len(acctest.Rows(t, got["rules"], "rules")) != 1 || acctest.Object(t, got["options"], "options")["policy_forward"] != "ACCEPT" || got["aliases"] != nil {
		t.Errorf("labnet's firewall = %v", got)
	}
	s.Call(t, "firewall_options_set", map[string]any{"vnet": "labnet", "settings": map[string]any{"enable": "1"}})
	if sent := p.Last("PUT /cluster/sdn/vnets/labnet/firewall/options").Sent("enable"); sent != `"1"` {
		t.Errorf("firewall_options_set sent enable %s", sent)
	}
	if msg := s.CallErr(t, "firewall_alias_set", map[string]any{"vnet": "labnet", "name": "office", "cidr": "192.0.2.10"}); !strings.Contains(msg, "only the cluster's firewall and a guest's have aliases") {
		t.Errorf("an alias on a vnet = %q", msg)
	}
	if msg := s.CallErr(t, "firewall_get", map[string]any{"vnet": "nonet"}); !strings.Contains(msg, "nonet") {
		t.Errorf("a vnet not there = %q", msg)
	}
}

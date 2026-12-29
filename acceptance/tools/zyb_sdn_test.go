//go:build acceptance

package tools_test

import (
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// standIn is a server the nodes reach at the address they reach this machine at, answering every call with an empty list as JSON: enough for PVE to
// take it as a NetBox or PowerDNS server that works, which it checks one is when one is added.
func standIn(t *testing.T) string {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	return "http://" + net.JoinHostPort(test.pbs.server, port)
}

// A zone that hands out addresses is made and applied, and an address of its vnet held for a card, moved to another and freed; the vnet's own
// firewall is read and set; then the zone is removed and that applied too.
//
//nolint:paralleltest // the tests share one PVE
func TestAVnetsFixedAddressesAndFirewallAreSet(t *testing.T) {
	const zone, vnet, subnet = "dhcp", "dhcpnet", "10.98.0.0/24"
	// what waits is thrown away first, so what was applied is then removed and applied
	suite.PutBack(t, "sdn_apply", map[string]any{"wait": 300})
	removeLater(t, "sdn_zone_delete", map[string]any{"zone": zone, "confirm": true}, "there is no zone")
	removeLater(t, "sdn_vnet_delete", map[string]any{"vnet": vnet, "confirm": true}, "there is no vnet")
	removeLater(t, "sdn_subnet_delete", map[string]any{"vnet": vnet, "subnet": subnet, "confirm": true}, "there is no vnet", "has no subnet")
	suite.PutBack(t, "sdn_rollback", map[string]any{"confirm": true})

	waiting := func() []string { return acctest.Strs(t, suite.Call(t, "sdn_list", nil)["waiting"], "waiting") }
	if w := waiting(); len(w) != 0 {
		t.Fatalf("changes wait already: %v", w)
	}

	// PVE's DHCP needs dnsmasq on the nodes to hand addresses out, but holds them without it
	suite.Call(t, "sdn_zone_create", map[string]any{"zone": zone, "type": "simple", "settings": map[string]any{"ipam": "pve", "dhcp": "dnsmasq"}})
	suite.Call(t, "sdn_vnet_create", map[string]any{"vnet": vnet, "zone": zone})
	suite.Call(t, "sdn_subnet_create", map[string]any{"vnet": vnet, "subnet": subnet, "gateway": "10.98.0.1", "dhcp_ranges": []any{"10.98.0.100-10.98.0.199"}})
	if msg := suite.CallErr(t, "sdn_ip_set", map[string]any{"vnet": vnet, "ip": "10.98.0.50", "mac": "BC:24:11:98:00:01"}); !strings.Contains(msg, "sdn_apply a new subnet first") {
		t.Errorf("holding an address before the subnet is applied = %q", msg)
	}
	if applied := suite.Call(t, "sdn_apply", map[string]any{"wait": 300}); !acctest.BoolOf(acctest.Object(t, applied["task"], "task")["ok"]) {
		t.Fatalf("sdn_apply = %v", applied)
	}

	suite.Call(t, "sdn_ip_set", map[string]any{"vnet": vnet, "ip": "10.98.0.50", "mac": "BC:24:11:98:00:01"})
	if moved := suite.Call(t, "sdn_ip_set", map[string]any{"vnet": vnet, "ip": "10.98.0.50", "mac": "BC:24:11:98:00:02"}); !strings.Contains(strings.Join(acctest.Strs(t, moved["changes"], "changes"), " "), "from BC:24:11:98:00:01 to BC:24:11:98:00:02") {
		t.Errorf("moving the address = %v", moved)
	}
	held := acctest.Rows(t, suite.Call(t, "sdn_ip_list", map[string]any{"vnet": vnet})["addresses"], "addresses")
	if !slices.ContainsFunc(held, func(a map[string]any) bool { return a["ip"] == "10.98.0.50" && a["mac"] == "BC:24:11:98:00:02" }) {
		t.Errorf("sdn_ip_list = %v", held)
	}
	if freed := suite.Call(t, "sdn_ip_delete", map[string]any{"vnet": vnet, "ip": "10.98.0.50", "confirm": true}); !acctest.BoolOf(freed["removed"]) {
		t.Errorf("sdn_ip_delete = %v", freed)
	}

	// a vnet has a firewall of its own, for what crosses it
	if fw := suite.Call(t, "firewall_get", map[string]any{"vnet": vnet}); fw["firewall"] != "the vnet "+vnet+"'s firewall" {
		t.Errorf("the vnet's firewall = %v", fw)
	}
	suite.Call(t, "firewall_options_set", map[string]any{"vnet": vnet, "settings": map[string]any{"log_level_forward": "info"}})
	suite.Call(t, "firewall_options_set", map[string]any{"vnet": vnet, "remove": []any{"log_level_forward"}})
	status := suite.Call(t, "sdn_status", map[string]any{"node": layout.Node, "zone": zone})
	if zones := acctest.Rows(t, status["zones"], "zones"); !slices.ContainsFunc(zones, func(z map[string]any) bool { return z["zone"] == zone }) {
		t.Errorf("sdn_status = %v", status)
	}

	for _, step := range []struct {
		tool string
		args map[string]any
	}{
		{"sdn_subnet_delete", map[string]any{"vnet": vnet, "subnet": subnet, "confirm": true}},
		{"sdn_vnet_delete", map[string]any{"vnet": vnet, "confirm": true}},
		{"sdn_zone_delete", map[string]any{"zone": zone, "confirm": true}},
	} {
		if got := suite.Call(t, step.tool, step.args); !acctest.BoolOf(got["removed"]) {
			t.Errorf("%s = %v", step.tool, got)
		}
	}
	if got := suite.Call(t, "sdn_apply", map[string]any{"wait": 300}); !acctest.BoolOf(acctest.Object(t, got["task"], "task")["ok"]) || len(waiting()) != 0 {
		t.Errorf("applying the removal = %v", got)
	}
}

// The network's routing parts are made and changed: a controller, a fabric and a node in it, a prefix list and a route map, which wait to be
// applied and are previewed; an IPAM and a DNS server, used at once. Each is removed, and what is left waiting thrown away.
//
//nolint:paralleltest // the tests share one PVE
func TestTheNetworksOtherPartsAreMadeAndThrownAway(t *testing.T) {
	at := standIn(t)
	// whatever is left waiting is thrown away however far the test got; an IPAM and a DNS server take effect at once, so each goes on its own
	suite.PutBack(t, "sdn_rollback", map[string]any{"confirm": true})
	removeLater(t, "sdn_ipam_delete", map[string]any{"id": "nblab", "confirm": true}, "there is no IPAM")
	removeLater(t, "sdn_dns_delete", map[string]any{"id": "pdnslab", "confirm": true}, "there is no DNS server")

	waiting := func() []string { return acctest.Strs(t, suite.Call(t, "sdn_list", nil)["waiting"], "waiting") }
	if w := waiting(); len(w) != 0 {
		t.Fatalf("changes wait already: %v", w)
	}
	suite.Call(t, "sdn_controller_create", map[string]any{"id": "evpnlab", "type": "evpn", "settings": map[string]any{"asn": "65000", "peers": "192.0.2.11,192.0.2.12"}})
	if got := suite.Call(t, "sdn_controller_update", map[string]any{"id": "evpnlab", "settings": map[string]any{"peers": "192.0.2.11"}}); len(acctest.Strs(t, got["changes"], "changes")) != 1 {
		t.Errorf("sdn_controller_update = %v", got)
	}
	suite.Call(t, "sdn_fabric_create", map[string]any{"id": "fablab", "type": "openfabric", "settings": map[string]any{"ip_prefix": "10.250.0.0/24"}})
	suite.Call(t, "sdn_fabric_update", map[string]any{"id": "fablab", "settings": map[string]any{"ip_prefix": "10.251.0.0/24"}})
	suite.Call(t, "sdn_fabric_node_set", map[string]any{"fabric": "fablab", "node": layout.Node, "ip": "10.251.0.1", "interfaces": []any{"name=enp0s4"}})
	if got := suite.Call(t, "sdn_fabric_node_set", map[string]any{"fabric": "fablab", "node": layout.Node, "ip": "10.251.0.11"}); !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"set ip from 10.251.0.1 to 10.251.0.11"}) {
		t.Errorf("changing the node in the fabric = %v", got)
	}

	suite.Call(t, "sdn_prefix_list_set", map[string]any{"id": "plab", "entries": []any{map[string]any{"action": "permit", "prefix": "10.0.0.0/8", "le": 24}}})
	if got := suite.Call(t, "sdn_prefix_list_set", map[string]any{"id": "plab", "entries": []any{map[string]any{"action": "permit", "prefix": "10.0.0.0/8", "le": 24}, map[string]any{"action": "deny", "prefix": "0.0.0.0/0", "le": 32}}}); len(acctest.Strs(t, got["changes"], "changes")) != 1 {
		t.Errorf("adding an entry to the prefix list = %v", got)
	}
	suite.Call(t, "sdn_route_map_set", map[string]any{"route_map": "rmlab", "order": 10, "action": "permit", "match": []any{"key=ip-address-prefix-list,value=plab"}, "set": []any{"key=local-preference,value=200"}})
	if got := suite.Call(t, "sdn_route_map_set", map[string]any{"route_map": "rmlab", "order": 10, "action": "permit", "match": []any{"key=ip-address-prefix-list,value=plab"}}); !slices.ContainsFunc(acctest.Strs(t, got["changes"], "changes"), func(c string) bool { return strings.HasPrefix(c, "took away set,") }) {
		t.Errorf("an entry made what it was given = %v", got)
	}

	listed := suite.Call(t, "sdn_list", nil)
	fabric := acctest.Rows(t, listed["fabrics"], "fabrics")
	if len(fabric) != 1 || len(acctest.Rows(t, fabric[0]["nodes"], "nodes")) != 1 || len(acctest.Rows(t, listed["controllers"], "controllers")) != 1 || len(acctest.Rows(t, listed["route_maps"], "route_maps")) != 1 {
		t.Errorf("sdn_list = %v", listed)
	}
	if w := acctest.Strs(t, listed["waiting"], "waiting"); len(w) != 5 {
		t.Errorf("waiting = %v", w)
	}

	// what applying would change on each node is shown, or why PVE would refuse it there
	dry := suite.Call(t, "sdn_apply", map[string]any{"dry_run": true})
	preview := acctest.Rows(t, dry["preview"], "preview")
	if len(preview) != 2 || slices.ContainsFunc(preview, func(p map[string]any) bool { return p["routing"] == nil && p["networks"] == nil && p["refused"] == nil }) {
		t.Errorf("sdn_apply's preview = %v", dry)
	}

	// an IPAM and a DNS server are checked by PVE against a server it reaches when added and changed, and used at once
	suite.Call(t, "sdn_ipam_create", map[string]any{"id": "nblab", "type": "netbox", "settings": map[string]any{"url": at + "/api"}, "secret_file": secretFile(t, "netbox-lab-token-8f3e2c71")})
	suite.Call(t, "sdn_ipam_update", map[string]any{"id": "nblab", "settings": map[string]any{"url": at + "/netbox/api"}})
	suite.Call(t, "sdn_dns_create", map[string]any{"id": "pdnslab", "type": "powerdns", "settings": map[string]any{"url": at + "/api/v1/servers/localhost", "ttl": "300"}, "secret_file": secretFile(t, "powerdns-lab-key-5b19d04a")})
	if got := suite.Call(t, "sdn_dns_update", map[string]any{"id": "pdnslab", "settings": map[string]any{"ttl": "600"}}); !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"set ttl from 300 to 600"}) {
		t.Errorf("sdn_dns_update = %v", got)
	}
	for _, step := range []struct {
		tool string
		args map[string]any
	}{
		{"sdn_dns_delete", map[string]any{"id": "pdnslab", "confirm": true}},
		{"sdn_ipam_delete", map[string]any{"id": "nblab", "confirm": true}},
		{"sdn_route_map_delete", map[string]any{"route_map": "rmlab", "confirm": true}},
		{"sdn_prefix_list_delete", map[string]any{"id": "plab", "confirm": true}},
		{"sdn_fabric_node_delete", map[string]any{"fabric": "fablab", "node": layout.Node, "confirm": true}},
		{"sdn_fabric_delete", map[string]any{"id": "fablab", "confirm": true}},
		{"sdn_controller_delete", map[string]any{"id": "evpnlab", "confirm": true}},
	} {
		if got := suite.Call(t, step.tool, step.args); !acctest.BoolOf(got["removed"]) {
			t.Errorf("%s = %v", step.tool, got)
		}
	}

	// a zone and its vnet left waiting are thrown away, and a lock no program holds is freed
	suite.Call(t, "sdn_zone_create", map[string]any{"zone": "toss", "type": "simple"})
	suite.Call(t, "sdn_vnet_create", map[string]any{"vnet": "tossnet", "zone": "toss"})
	if asked := suite.Call(t, "sdn_rollback", nil); len(acctest.Strs(t, asked["would_go"], "would_go")) != 2 || acctest.BoolOf(asked["removed"]) {
		t.Errorf("sdn_rollback without confirm = %v", asked)
	}
	if got := suite.Call(t, "sdn_rollback", map[string]any{"confirm": true}); !acctest.BoolOf(got["removed"]) || len(waiting()) != 0 {
		t.Errorf("sdn_rollback = %v", got)
	}
	suite.Call(t, "sdn_unlock", map[string]any{"dry_run": true})
	suite.Call(t, "sdn_unlock", nil)
}

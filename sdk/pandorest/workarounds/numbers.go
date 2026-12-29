package workarounds

import (
	pandorest "github.com/katbyte/pandorest/importer/workarounds"
)

// numbersAsText are the places a live PVE was found to write numbers as text, "3" for 3: each is held as client.Integer or client.Decimal, which
// read both, since a client that read them as numbers would fail on the whole answer.
var numbersAsText = []pandorest.Workaround{
	pandorest.NumbersAsText(pandorest.About{
		Name: Service + "-keep-numbers-as-text", Service: Service,
		Bug: "a backup job's prune-backups is described as whole numbers, and each is written as text",
	}, "GET /api2/json/cluster/backup [].prune-backups.keep-*", "GET /api2/json/cluster/backup/{id} prune-backups.keep-*"),
	pandorest.NumbersAsText(pandorest.About{
		Name: Service + "-cluster-numbers-as-text", Service: Service,
		Bug: "a cluster's nodes, and how a node joins it, are described as giving each node's id and votes as whole numbers, and each is written as text",
	}, "GET /api2/json/cluster/config/join nodelist[].nodeid", "GET /api2/json/cluster/config/join nodelist[].quorum_votes", "GET /api2/json/cluster/config/nodes [].nodeid", "GET /api2/json/cluster/config/nodes [].quorum_votes"),
	pandorest.NumbersAsText(pandorest.About{
		Name: Service + "-container-pressure-as-text", Service: Service,
		Bug: "a running container's pressure is described as numbers, and each is written as text, where a virtual machine's is written as numbers",
	}, "GET /api2/json/nodes/{node}/lxc [].pressure*", "GET /api2/json/nodes/{node}/lxc/{vmid}/status/current pressure*"),
	pandorest.NumbersAsText(pandorest.About{
		Name: Service + "-container-prefix-as-text", Service: Service,
		Bug: "a running container's addresses are described as giving each one's prefix length as a whole number, and each is written as text",
	}, "GET /api2/json/nodes/{node}/lxc/{vmid}/interfaces [].ip-addresses[].prefix"),
}

package workarounds

import (
	pandorest "github.com/katbyte/pandorest/importer/workarounds"
	"github.com/katbyte/pandorest/openapi"
)

// storageSettings are the settings a storage can have, which PVE answers for each in the list of storages and for one read alone.
var storageSettings = map[string]*openapi.Schema{
	"type":          text("what kind of storage it is: dir, lvmthin, zfspool, nfs, cifs, rbd, pbs and the like"),
	"content":       text("what it holds, names joined by commas: images, rootdir, backup, iso, vztmpl, snippets, import"),
	"shared":        yesNo("whether every node sees the same storage"),
	"disable":       yesNo("whether it is set up and not in use"),
	"nodes":         text("the only nodes that use it, joined by commas; every node when not set"),
	"path":          text("where it is on a node, for a storage kept in a folder"),
	"server":        text("the server it is on, for a storage across the network"),
	"port":          number("the server's port, when not the usual"),
	"datastore":     text("for a Proxmox Backup Server, the datastore the backups go to"),
	"namespace":     text("for a Proxmox Backup Server, the namespace in the datastore"),
	"fingerprint":   text("for a Proxmox Backup Server, its certificate's fingerprint"),
	"username":      text("for a Proxmox Backup Server, the user it is signed in to as"),
	"prune-backups": text("which backups it keeps when they are pruned, e.g. keep-last=3,keep-daily=7"),
	"digest":        text("a checksum of the storage setup, which a change can be made against so that it fails if another came first"),
	"thinpool":      text("for LVM thin storage, the thin pool it is in"),
	"vgname":        text("for LVM storage, the volume group it is in"),
}

// The fields PVE answers that its description leaves out, so the client would drop them. Each is checked against a real PVE by acceptance/pve.
var answers = []pandorest.Workaround{
	pandorest.UndeclaredProperties(pandorest.About{
		Name: Service + "-storage-settings", Service: Service,
		Bug: "the list of storages, and one storage read alone, are described as giving only its name, and give every setting it has: its kind, what it holds, where it is",
	}, map[string]map[string]*openapi.Schema{
		"GET /api2/json/storage []":        storageSettings,
		"GET /api2/json/storage/{storage}": storageSettings,
	}),
}

// The fields the import would learn wrong from what a live PVE answered, so each is set out: a yes or no seen as 1 or 0, which reads as a number,
// and a number written as text, which a numbers-as-text workaround holds only once the field is declared.
var more = []pandorest.Workaround{
	pandorest.UndeclaredProperties(pandorest.About{
		Name: Service + "-left-out-flags", Service: Service,
		Bug: "some yes-or-no fields are left out of the description, and are written as 1 or 0, which reads as a number",
	}, map[string]map[string]*openapi.Schema{
		"GET /api2/json/nodes/{node}/qemu/{vmid}/snapshot []":                       {"running": yesNo("for the guest as it is now, whether it is running")},
		"GET /api2/json/nodes/{node}/lxc/{vmid}/snapshot []":                        {"running": yesNo("for the guest as it is now, whether it is running")},
		"GET /api2/json/nodes/{node}/network/{iface}":                               {"active": yesNo("whether it is up"), "autostart": yesNo("whether it is brought up at boot")},
		"GET /api2/json/pools/{poolid} members[]":                                   {"template": yesNo("whether the guest is a template")},
		"GET /api2/json/cluster/backup/{id}/included_volumes children[]":            {"leaf": yesNo("whether it holds nothing further")},
		"GET /api2/json/cluster/backup/{id}/included_volumes children[].children[]": {"leaf": yesNo("whether it holds nothing further")},
	}),
	pandorest.UndeclaredProperties(pandorest.About{
		Name: Service + "-cluster-node-fields", Service: Service,
		Bug: "the cluster's list of nodes is described as giving each only its name, and gives its id and votes, which are written as text",
	}, map[string]map[string]*openapi.Schema{
		"GET /api2/json/cluster/config/nodes []": {
			"nodeid":       number("the node's id in the cluster"),
			"quorum_votes": number("the node's votes towards the cluster being quorate"),
		},
	}),
}

// text is a field of text.
func text(description string) *openapi.Schema {
	return &openapi.Schema{Type: openapi.TypeString, Description: description}
}

// number is a field of a whole number.
func number(description string) *openapi.Schema {
	return &openapi.Schema{Type: openapi.TypeInteger, Description: description}
}

// yesNo is a yes-or-no field, held as client.Flag since PVE writes it as 1 or 0.
func yesNo(description string) *openapi.Schema {
	return &openapi.Schema{Type: openapi.TypeBoolean, Description: description}
}

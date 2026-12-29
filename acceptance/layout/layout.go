// Package layout is what the throwaway PVE the live tests run against is made to hold: the program that sets one up goes by it, and so do the tests
// that expect to find it. Change something here and both change with it. Every name in it is made up.
package layout

// Node is the one node's name, and Domain the made-up domain it is in. A live test refuses to run against a PVE with any other node, which is how it
// knows the PVE in front of it is the one made to be thrown away.
const (
	Node   = "pve1"
	Domain = "example.net"
)

// Second is the other node, installed beside pve1 and left on its own, and Cluster the cluster the live tests make of the two and add it to, as
// an operator would. A cluster can be made only once, so a test that finds it made already checks it rather than making it again.
const (
	Second  = "pve2"
	Cluster = "lab"
)

// Nodes are every node the throwaway PVE may have.
var Nodes = []string{Node, Second}

// Address is each node's address on the link between the two machines, which is how they reach each other, and LinkPrefix that network's
// prefix length. The addresses are made up, from the range kept for examples.
var Address = map[string]string{Node: "192.0.2.11", Second: "192.0.2.12"}

const LinkPrefix = 24

// Root is the administrator PVE is installed with, and Token the API token made for it, which may do anything: the tools' live tests and the SDK's
// run as it. Auditor is a second user who may read everything and change nothing, with its own token, for the tests of what a reader is refused.
const (
	Root         = "root@pam"
	Token        = "mcp-test"
	Auditor      = "auditor@pve"
	AuditorToken = "read"
)

// BackupStorage is where the backups go: the storage in a folder that the installer makes, which holds backups among other things. The jobs keep
// the last three of each guest's.
const (
	BackupStorage = "local"
	BackupKeep    = "keep-last=3"
)

// Pool is a resource pool of some of the guests, which a backup job takes.
const Pool = "lab"

// The guests. web is a virtual machine with no operating system or disk, which starts and sits in its firmware's boot menu, running and tagged. db is
// a small Alpine container in the pool, stopped, which shuts down and reboots when asked, as a machine with no system cannot. The third is a template.
// None needs hardware help to run, so they run in an emulated PVE; db's system is fetched from Proxmox's own list of container templates.
const (
	WebVM          = 100
	WebName        = "web"
	DB             = 101
	DBName         = "db"
	DBTemplate     = "alpine-"
	DBRootStorage  = "local-lvm"
	TemplateVM     = 900
	Template       = "base-template"
	TemplateFolder = "local"
)

// The backup jobs: Nightly takes every guest to BackupStorage, and PoolJob only the pool's, and is disabled.
const (
	Nightly         = "nightly"
	NightlySchedule = "02:00"
	PoolJob         = "lab-weekly"
	PoolSchedule    = "sat 03:00"
)

// The Proxmox Backup Server the live tests add as a storage: pbs-mcp's own throwaway one, run beside the nodes. The backups go to a namespace
// of a datastore it fills with made-up backups, which holds none of these guests', so what a test takes is all there is of a guest in it.
const (
	PBSStorage   = "pbs1"
	PBSDatastore = "backups"
	PBSNamespace = "lab"
)

// Tag is a tag on the web machine.
const Tag = "frontend"

# What PVE says about its API, and what it leaves out

`pve-apidoc-<version>.json` is Proxmox VE's own description of its API, as its web interface's API viewer reads it, taken from Proxmox's `pve-docs` package by `api-defs/get.sh <version>`. `pve-<version>/` is the same imported by pandorest, and `sdk/pve` is generated from that by `make generate`.

Where a real PVE answers otherwise, a named workaround in `sdk/pandorest/workarounds` puts the client right, and a live test in `acceptance/pve` found it and holds it. Each is listed here.

## Yes and no are written as 1 and 0

A field described as a boolean comes as `1` or `0` in nearly every answer, and as `true` or `false` in a few. In a call's address PVE refuses `true` and `false`, saying the type check failed, and takes only `1` and `0`. pandorest's `Flags` reads both, and sends `1` and `0` in an address. The canned PVE refuses `true` and `false` there too.

## Numbers written as text

Each is a `client.Integer` or `client.Decimal`, which read both.

**`pve-keep-numbers-as-text`.** A backup job's rule for which backups to keep is described as whole numbers, and written as text: `"keep-last": "3"`. Read as numbers, the whole list of jobs fails.

**`pve-cluster-numbers-as-text`.** A cluster's nodes, and how a node joins it, give each node's id and votes as text: `"nodeid": "1"`.

**`pve-container-pressure-as-text`.** A running container's pressure figures are described as numbers, and written as text: `"pressurecpusome": "1.85"`. A virtual machine's are written as numbers.

**`pve-container-prefix-as-text`.** A running container's addresses give each prefix length as text: `"prefix": "24"`.

## Fields the description leaves out

`pve-answers-<version>.json` is the shape of what a live PVE answered to each read, never a value, noted by `acceptance/pve` with both test guests running. With it the import gives each record the fields it was seen to send that the description leaves out. A number only ever seen as 0 is learned as a fraction. A few fields are set out by hand, as learning would get them wrong or never see them:

| workaround | where | fields |
|---|---|---|
| `pve-storage-settings` | the list of storage, and one storage read alone | every setting, those of a backup server too, which the live tests' storage lacks |
| `pve-left-out-flags` | snapshots, a network card, a pool's guests, what a backup job takes in | `running`, `active`, `autostart`, `template`, `leaf`: written as `1` or `0` |
| `pve-cluster-node-fields` | the cluster's nodes | `nodeid`, `quorum_votes`, written as text |

## How a PVE behaves

**The scheduler starts after the API.** On a PVE just booted, making a backup job fails, saying a lock file cannot be made, until `pvescheduler` is running. The test setup waits for it.

**An emulated PVE drops connections asked many things at once.** The live tests ask one thing at a time.

**No API token may make a cluster.** Making one and removing a node are refused for every token, root's own included, saying `user != root@pam`. Only root signed in with its password may.

**A cluster shows a moment after it is made.** Just after the task that makes it ends, the node may still say it is on its own. `cluster_create` waits for it.

**A cluster of two has no quorum with one node off.** PVE removes no node then, and its API cannot lower the votes the cluster needs: `pvecm expected 1` on the node that is up does. `cluster_node_remove` says so.

**A node being added changes its certificate.** Its API restarts partway with one the cluster signed, and a request in that moment fails. `cluster_join` waits for the node and its new certificate.

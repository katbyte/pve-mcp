# Tools

pve-mcp has 225 tools: 70 that read, 110 that write and 45 that delete. Each is named for what it acts on, then what it does: `guest_list`, `guest_snapshot_create`, `audit_backups`.

A session only reads until it is told it may do more. Tools that write load with `--enable-write`, and tools that delete only with `--enable-delete` as well. With `--ask` beside them, each call of a tool they load asks you first, apart from a dry run or a removal without `confirm`. A delete, and going back to a snapshot, still change nothing without `confirm: true`, and answer what would be lost. Every other write takes `dry_run`.

`pve-mcp tools` lists what the flags given would load, and needs no PVE. This page is written from the tools themselves by `go test ./cli/ -run TestTheToolsPageIsWhatIsRegistered -update`, and that test fails while it is out of date.

## Toolsets

**The default is `core` and `audit`: 16 tools that read, about 2,600 tokens.** Every tool's description takes room in a client's context before anyone asks a question, so `--toolsets` loads only the sets a session needs, and `core` always comes along.

| toolset | tools | with core | ~tokens with core |
|---|---|---|---|
| [`core`](#core) | 9 | 9 | 1,400 |
| [`audit`](#audit) | 7 | 16 | 2,600 |
| [`backups`](#backups) | 10 | 19 | 4,200 |
| [`guests`](#guests) | 15 | 24 | 4,400 |
| [`provision`](#provision) | 17 | 26 | 5,900 |
| [`storage`](#storage) | 9 | 18 | 4,100 |
| [`tasks`](#tasks) | 1 | 10 | 1,600 |
| [`nodes`](#nodes) | 25 | 34 | 6,300 |
| [`hardware`](#hardware) | 10 | 19 | 3,100 |
| [`disks`](#disks) | 6 | 15 | 2,800 |
| [`cluster`](#cluster) | 8 | 17 | 2,800 |
| [`ha`](#ha) | 11 | 20 | 3,600 |
| [`sdn`](#sdn) | 35 | 44 | 8,700 |
| [`replication`](#replication) | 5 | 14 | 2,300 |
| [`firewall`](#firewall) | 12 | 21 | 4,800 |
| [`access`](#access) | 32 | 41 | 7,400 |
| [`monitor`](#monitor) | 13 | 22 | 3,900 |
| `all` | 225 | 225 | 47,100 |

Tokens are what the model sees: each tool's name, description and inputs, measured over a real `tools/list` at four bytes a token, with every tool in the set loaded. A session that only reads loads fewer.

`--toolsets` also takes a family, every tool whose name starts with it: `guest`, `backup`, `task` and so on. `--allow-tools` adds single tools by name and `--deny-tools` takes them away.

## core

| tool | needs | what it does |
|---|---|---|
| `server_info` | nothing | Check the PVE answers and say what it is: its version, the cluster and how many of its nodes are up, and what the API token may do across the cluster. |
| `node_list` | nothing | List the cluster's nodes by name: whether each is up, how busy its processors and memory are, how long it has been running, and its certificate's fingerprint. |
| `node_get` | nothing | Describe one node: the Proxmox VE version and kernel it runs, its processors and how busy they are, its memory, how full its root file system is, and how long it has been up. |
| `guest_list` | nothing | List the cluster's guests, virtual machines and containers together, by id: where each runs, whether it is up, what it is given and uses, its tags and pool, and any lock on it. |
| `guest_get` | nothing | Describe one guest, virtual machine or container: whether it is up and what it uses, whether it starts with its node and is protected, and every setting in its configuration, disks and network cards included. |
| `storage_list` | nothing | List the storages the cluster keeps guests' disks, backups and images on: what kind each is, what it holds, which nodes use it, and how full it is on each. |
| `task_list` | nothing | List what the cluster's nodes have done and are doing, newest first: backups, starts, migrations, snapshots, each with who started it, when, how long it took and how it ended. |
| `task_get` | nothing | Say how one task is doing: running, or how it ended, with when it started and ended and who started it. |
| `task_log` | nothing | Show what a task wrote as it ran, line by line: what a backup copied and how fast, and why a task failed, which is in its last lines (tail). |

## audit

| tool | needs | what it does |
|---|---|---|
| `audit_all` | nothing | Run every audit at its usual limits and say what is wrong with the cluster, the gravest first: nodes down, disks failing, storage full or out of reach, guests with no recent backup, guests left locked, tasks that failed, users and tokens near their end. |
| `audit_access` | nothing | Find what is wrong with who may sign in: a user or API token that has stopped working or soon will, and a user whose second factor is locked. |
| `audit_backups` | nothing | Find guests that are not safely backed up: one no enabled job takes, one with no backup, one whose newest backup is old, a backup that failed its check on a Proxmox Backup Server, and a job whose storage is missing or cannot hold backups. |
| `audit_storage` | nothing | Find storage in trouble: one a node cannot reach, and one nearly full, on each node that uses it. |
| `audit_guests` | nothing | Find guests in trouble: one left locked, one high availability gave up on, one set to start with its node that is stopped, and snapshots kept long after the change they were taken for. |
| `audit_nodes` | nothing | Find what is wrong with the cluster and its nodes: a cluster that has lost quorum, a node that is down, a root file system or memory nearly full, a certificate near its end, one of PVE's services stopped, a disk failing or worn out, a ZFS pool not well, and updates waiting. |
| `audit_tasks` | nothing | Find what went wrong on the nodes lately: a backup that failed, any other task that failed, and a task that has run far longer than tasks do. |

## backups

| tool | needs | what it does |
|---|---|---|
| `backup_job_list` | nothing | List the cluster's backup jobs: when each runs and runs next, which guests it takes, the storage it puts them on, and which backups it keeps. |
| `backup_job_get` | nothing | Describe one backup job and name the guests it takes as the cluster stands now: all of them less those left out, a pool's, or the ones it names. |
| `guest_backups` | nothing | Say how one guest is backed up: the jobs that take it and its backups on every storage, newest first, each named as Proxmox Backup Server names it (backup_type, backup_id, backup_time, datastore, namespace), so a pbs MCP server can be asked whether a backup landed and was checked. |
| `backup_run` | `--enable-write` | Back up one guest now, to a storage that holds backups, as a job would. |
| `backup_job_create` | `--enable-write` | Make a backup job: when it runs, which guests it takes (all of them less some, those it names, or a pool's), the storage it backs them up to, and which backups it keeps. |
| `backup_job_update` | `--enable-write` | Change a backup job: its schedule, storage, which guests it takes, how, which backups it keeps, and whether it runs. |
| `backup_job_delete` | `--enable-delete` | Remove a backup job, so the guests it took are no longer backed up by it. |
| `backup_config` | nothing | Read the configuration a backup holds of its guest, as it was when backed up: its disks, memory, network and the rest, to see what restoring it brings back. |
| `guest_restore` | `--enable-write` | Restore a guest from a backup, as a new guest, or over the guest with that id with replace, whose disks it then replaces. |
| `backup_prune` | `--enable-delete` | Remove the backups on a storage that its keep settings, or those given, do not keep, for every guest or one. |

## guests

| tool | needs | what it does |
|---|---|---|
| `guest_agent` | nothing | Ask a virtual machine's guest agent about the system inside it: unless a command is given, its system, host name and every network card's addresses, which PVE cannot see otherwise. |
| `guest_bulk` | `--enable-write` | Start, shut down, suspend or move many guests at once, in one task, a few at a time. |
| `guest_snapshot_list` | nothing | List a guest's snapshots, oldest first: when each was taken, what for, and whether it holds a virtual machine's memory. |
| `guest_start` | `--enable-write` | Start a guest that is stopped. |
| `guest_shutdown` | `--enable-write` | Ask a guest to shut itself down, as pressing its power button does, and wait for it: what it was doing is closed cleanly. |
| `guest_stop` | `--enable-write` | Stop a guest at once, as pulling its plug does: what it was writing may be lost. |
| `guest_reboot` | `--enable-write` | Restart a running guest cleanly: it shuts itself down and starts again, with any change to its setup that waits for a restart. |
| `guest_suspend` | `--enable-write` | Pause a running virtual machine where it is, keeping its memory, or with to_disk save its memory to disk and stop it. |
| `guest_resume` | `--enable-write` | Carry on a virtual machine that is paused, or that guest_suspend saved to disk, from where it was. |
| `guest_reset` | `--enable-write` | Restart a running virtual machine at once, as pressing its reset button does: what it was writing may be lost. |
| `guest_migrate` | `--enable-write` | Move a guest to another node of the cluster. |
| `guest_snapshot_create` | `--enable-write` | Take a snapshot of a guest, to go back to if a change goes wrong. |
| `guest_snapshot_update` | `--enable-write` | Write what a guest's snapshot was taken for, in place of what it says now. |
| `guest_snapshot_rollback` | `--enable-write` | Put a guest back as it was when a snapshot was taken: everything written since is lost, and the guest is stopped unless the snapshot holds its memory. |
| `guest_snapshot_delete` | `--enable-delete` | Remove one of a guest's snapshots for good, giving back the space it held. |

## provision

| tool | needs | what it does |
|---|---|---|
| `template_list` | nothing | List the container templates: those Proxmox offers to download, by distribution and version, and where each is held already. |
| `template_download` | `--enable-write` | Fetch a container template Proxmox offers onto a storage, for guest_create to make containers from. |
| `guest_create` | `--enable-write` | Make a guest: a container from a template (template_list, template_download), or a virtual machine, empty or booting an installer. |
| `guest_clone` | `--enable-write` | Copy a guest, most often a template, as a new guest. |
| `guest_config_set` | `--enable-write` | Change a guest's settings by PVE's own names, as guest_get gives them: memory, cores, tags, its description, a network card, a disk added by its size. |
| `guest_disk_resize` | `--enable-write` | Grow a guest's disk to the size given, running or not; the system inside then grows its partition and file system itself. |
| `guest_disk_move` | `--enable-write` | Move a guest's disk to another storage, a virtual machine's while it runs and a container's while it is stopped, or give it to another guest on the same node. |
| `guest_template_convert` | `--enable-write` | Make a stopped guest a template: it is never started again, and guest_clone copies it, linked copies sharing its disks. |
| `guest_delete` | `--enable-delete` | Remove a stopped guest for good, with its disks and snapshots. |
| `guest_import` | `--enable-write` | Make a virtual machine from an OVA file on an import storage, or from a guest on an ESXi host added as a storage, with the settings PVE reads from it and its disks copied whole. |
| `guest_cloudinit_get` | nothing | Read a virtual machine's cloud-init settings: its user, keys and network as its drive holds them, each change that waits for the drive to be made again, and on asking the file PVE makes from them. |
| `guest_cloudinit_update` | `--enable-write` | Make a running virtual machine's cloud-init drive again, with the changes that wait for it. |
| `pool_list` | nothing | List the resource pools, each with the guests and storages in it. |
| `pool_get` | nothing | Describe one resource pool: what it is for, and the guests, with where each runs and whether it is up, and the storages in it. |
| `pool_create` | `--enable-write` | Make a resource pool, and put guests and storages in it. |
| `pool_set` | `--enable-write` | Change a resource pool: what it is for, and the guests and storages in it. |
| `pool_delete` | `--enable-delete` | Remove an empty resource pool, and who may use it with it. |

## storage

| tool | needs | what it does |
|---|---|---|
| `storage_content` | nothing | List what a storage holds, newest first: guests' disks, backups, installer images and container templates, with their size and the guest each belongs to. |
| `storage_scan` | nothing | Find what there is to add as a storage, as a node sees it: an NFS server's exports, an SMB server's shares, a Proxmox Backup Server's datastores, an iSCSI portal's targets, or the node's own LVM volume groups, thin pools and ZFS pools. |
| `storage_add` | `--enable-write` | Add a storage of any kind, by PVE's own settings for it: a folder, an NFS or SMB share, an LVM volume group or thin pool, a ZFS pool, an iSCSI target, a Proxmox Backup Server and the rest. |
| `storage_add_pbs` | `--enable-write` | Add a Proxmox Backup Server as a storage the nodes back up to. |
| `storage_update` | `--enable-write` | Change a storage's settings, by PVE's own names: what it holds, the nodes that use it, which backups it keeps, turning it off and on, and the like. |
| `storage_download` | `--enable-write` | Download a file to a storage: an installer image, a container template or a disk image to import, from an address, or an OCI image from a registry as a container template. |
| `storage_volume_update` | `--enable-write` | Change a backup's notes, or keep it from being pruned or removed, protected, or let it be. |
| `storage_volume_delete` | `--enable-delete` | Remove a file from a storage for good: a backup, an installer image, a container template, or a disk no guest uses any more. |
| `storage_remove` | `--enable-delete` | Take a storage out of PVE's setup. |

## tasks

| tool | needs | what it does |
|---|---|---|
| `task_stop` | `--enable-write` | Stop a task that is running: a backup or a migration that should not go on. |

## nodes

| tool | needs | what it does |
|---|---|---|
| `node_network_list` | nothing | List a node's network cards, bridges, bonds and VLANs: each one's address, gateway, the cards a bridge joins, and whether it is up now, with any changes made and not yet applied. |
| `node_network_set` | `--enable-write` | Make a bridge, bond or VLAN on a node, or change a network card's or bridge's settings by PVE's names. |
| `node_network_delete` | `--enable-delete` | Remove a bridge, bond or VLAN from a node; it goes when node_network_apply puts the node's changes in place. |
| `node_network_apply` | `--enable-write` | Put a node's network changes in place, as node_network_set and node_network_delete leave them waiting, without restarting it; or, with revert, take them back. |
| `node_settings_get` | nothing | Read a node's own settings: the servers it looks names up with and its search domain, its time zone and clock, its hosts file, its description, the MAC address it is woken by, and how long it waits before starting its guests. |
| `node_settings_set` | `--enable-write` | Change a node's own settings: the servers it looks names up with, its search domain, its time zone, lines of its hosts file, and its description, wake-on-LAN address and the rest by PVE's names. |
| `node_service_list` | nothing | List the services PVE runs on a node, its API, cluster file system, high availability, firewall, scheduler, clock, mail and the rest: whether each runs, and whether it starts with the node. |
| `node_service_control` | `--enable-write` | Start, stop, restart or reload one of the services PVE runs on a node. |
| `node_power` | `--enable-write` | Reboot a node or shut it down, or wake one that is off with wake-on-LAN. |
| `node_maintenance` | `--enable-write` | Put a node into maintenance, so high availability moves the guests it looks after off it and puts none there, or bring it back. |
| `node_updates` | nothing | List the packages a node has updates for, as of its last node_updates_refresh, with the versions it has and would get, and the version of each Proxmox package it runs. |
| `node_update_history` | nothing | List the times a node's packages were installed, updated or removed, newest first, with what was run, by whom, and each package's versions. |
| `node_updates_refresh` | `--enable-write` | Have a node fetch the lists of what its repositories offer, as apt update does, so node_updates says what it can update. |
| `node_subscription_set` | `--enable-write` | Give a node its support subscription key, from a file, which opens the enterprise repository to it. |
| `node_subscription_delete` | `--enable-delete` | Take a node's support subscription key away, as before moving the key to another node; the enterprise repository is closed to it after. |
| `node_repository_list` | nothing | List the repositories a node takes its packages from, in each sources file, and which of those Proxmox offers it has on: enterprise, no-subscription, test, and Ceph's. |
| `node_repository_set` | `--enable-write` | Turn the repositories Proxmox offers on or off on a node, by handle: to take updates without a subscription, enable no-subscription and disable enterprise. |
| `node_journal` | nothing | Show a node's system log, oldest first: what its services, PVE's among them, and its kernel said. |
| `node_access_log` | nothing | Show who called a node's API and dashboard, from where, what they asked and what PVE answered: to find failed sign-ins, refusals, or what a user or token did. |
| `node_certificate_list` | nothing | List the certificates a node serves its API and dashboard with: whom each is for, who signed it, when it runs out, and its fingerprint. |
| `node_certificate_upload` | `--enable-write` | Have a node serve its API and dashboard with a certificate of your own, with its key read from a file and never answered; its web server restarts to take it. |
| `node_certificate_remove` | `--enable-delete` | Take away the certificate given a node, so it serves PVE's own again; its web server restarts to take it, and the fingerprint changes back. |
| `node_history` | nothing | Say how busy a node has been over the last hour, day, week, month, year or decade: the least, average and most of its processors' load, memory, swap, root disk and network, and every point when asked. |
| `guest_history` | nothing | Say how busy a guest has been over the last hour, day, week, month, year or decade: the least, average and most of its processors' load, memory, disk reads and writes and network, and every point when asked. |
| `storage_history` | nothing | Say how full a storage has been over the last hour, day, week, month, year or decade, as one node sees it: the least, average and most it held and its size, and every point when asked. |

## hardware

| tool | needs | what it does |
|---|---|---|
| `node_hardware` | nothing | List a node's PCI and USB devices, with the addresses and ids a guest's settings take to pass one through, and the IOMMU group of each PCI device. |
| `node_capabilities` | nothing | List what a virtual machine on a node can be given: the processor models its cpu setting takes, custom ones among them, and the machine types its machine setting takes. |
| `mapping_list` | nothing | List the cluster's mappings: a PCI or USB device, or a folder to share with guests, named once for the cluster with each node's own device or path, so a guest given it can move between nodes. |
| `mapping_create` | `--enable-write` | Map a PCI or USB device, or a folder to share with guests, once for the cluster, with each node's own device or path. |
| `mapping_update` | `--enable-write` | Change a mapping: each node's device or folder, given whole in place of what it has, or its description. |
| `mapping_delete` | `--enable-delete` | Remove a mapping. |
| `cpu_model_list` | nothing | List the CPU models made for the cluster's virtual machines: the model each is based on and the flags it turns on or off. |
| `cpu_model_create` | `--enable-write` | Make a CPU model for the cluster's virtual machines, from a model the nodes have with flags turned on or off, so guests that move between nodes with different processors see the same one. |
| `cpu_model_update` | `--enable-write` | Change a CPU model: the model it is based on, its flags, or its other settings. |
| `cpu_model_delete` | `--enable-delete` | Remove a CPU model. |

## disks

| tool | needs | what it does |
|---|---|---|
| `node_disk_list` | nothing | List a node's disks: model, size, kind, health, how worn an SSD is, and what uses each, LVM, ZFS, a mount or partitions. |
| `node_disk_storage_list` | nothing | List the storage made on a node's own disks: LVM volume groups, LVM-thin pools, folders on a disk of their own, and ZFS pools, with how big and full each is and its health. |
| `node_disk_storage_create` | `--enable-write` | Make storage on a node's free disks, an LVM volume group, an LVM-thin pool, a folder on a disk of its own, or a ZFS pool, and add it as a storage the cluster uses unless no_storage is given. |
| `node_disk_storage_delete` | `--enable-delete` | Take apart storage made on a node's disks, and the storage the cluster uses on it, losing all it holds; with wipe_disks the disks are wiped too. |
| `node_disk_initgpt` | `--enable-write` | Give a node's empty disk a GPT partition table, which some of what is made on a disk needs. |
| `node_disk_wipe` | `--enable-delete` | Wipe a node's disk or partition, its partition table and what is on it, so it is free for something else. |

## cluster

| tool | needs | what it does |
|---|---|---|
| `cluster_get` | nothing | Describe the cluster: its name, whether it is quorate, and each node with its id, whether it is online, its address, its votes and its certificate's fingerprint. |
| `cluster_create` | `--enable-write` | Make a cluster of the node this MCP server asks, which must be on its own; cluster_join then adds other nodes to it. |
| `cluster_join` | `--enable-write` | Add a node that is on its own, with no guests, to the cluster: the node is asked to join by way of the node this MCP server asks. |
| `cluster_node_remove` | `--enable-delete` | Remove a node from the cluster for good. |
| `cluster_options_get` | nothing | Read the settings the whole cluster shares (datacenter.cfg): the dashboard's keyboard and language, how guests migrate and over which network, what high availability does when a node shuts down, the ids new guests get, a web proxy, who mail comes from, tags, and the rest, by PVE's names. |
| `cluster_options_set` | `--enable-write` | Change the settings the whole cluster shares, by PVE's names, as cluster_options_get gives them, or take one away to put PVE's default back. |
| `cluster_log` | nothing | Read the cluster's log, newest first: tasks started and ended, who signed in, and what each node's services said, across every node. |
| `schedule_check` | nothing | Check a schedule for a backup, replication or other job before using it: PVE says when it would next run, or that it does not read it. |

## ha

| tool | needs | what it does |
|---|---|---|
| `ha_status` | nothing | Say how high availability is: whether the cluster is quorate, which node's manager decides, what each node's manager is doing, whether it is armed, and how many guests it looks after. |
| `ha_resource_list` | nothing | List the guests high availability looks after: what it is to keep each, how it is now and where, how often it is restarted or moved when it fails, and the rules that name it. |
| `ha_resource_add` | `--enable-write` | Have high availability look after a guest: restart it, or move it to another node, when it or its node fails. |
| `ha_resource_update` | `--enable-write` | Change how high availability looks after a guest: what to keep it (started to start it, stopped to stop it), how often to restart or move it when it fails, and whether it goes back to a preferred node. |
| `ha_resource_remove` | `--enable-delete` | Stop high availability looking after a guest: it is no longer restarted or moved when its node fails, and is left running or stopped as it is. |
| `ha_rule_list` | nothing | List high availability's rules of where guests may run: those that keep guests to some nodes, in order of preference, and those that keep guests together or apart. |
| `ha_rule_create` | `--enable-write` | Make a rule of where high availability runs guests: node-affinity keeps them to the nodes named, the highest priority first, and resource-affinity keeps them on one node or on different ones. |
| `ha_rule_update` | `--enable-write` | Change a rule of where high availability runs guests: the guests it names, the nodes it keeps them to and their priorities, whether it is strict, and whether it is followed at all. |
| `ha_rule_delete` | `--enable-delete` | Remove a rule of where high availability runs guests: the guests it named may then run on any node. |
| `ha_disarm` | `--enable-write` | Hold high availability off for the whole cluster, for work on its nodes or network: no guest is restarted or moved, and no node is fenced, until ha_arm. |
| `ha_arm` | `--enable-write` | Arm high availability again after ha_disarm: it takes up its guests again, restarting or moving one whose node fails. |

## sdn

| tool | needs | what it does |
|---|---|---|
| `sdn_list` | nothing | List the software-defined network: each zone with its kind and how it is on each node, the vnets in it that guests' cards go on and their subnets, its controllers, IPAMs, DNS servers, fabrics, prefix lists and route maps, and each change that waits for sdn_apply. |
| `sdn_zone_create` | `--enable-write` | Make a zone of the software-defined network, the kind of network its vnets share: simple, vlan, qinq, vxlan or evpn. |
| `sdn_zone_update` | `--enable-write` | Change a zone of the software-defined network by PVE's names for its settings: the nodes it is on, its bridge, MTU and the rest. |
| `sdn_zone_delete` | `--enable-delete` | Remove a zone of the software-defined network that holds no vnet; it goes from the nodes once sdn_apply. |
| `sdn_vnet_create` | `--enable-write` | Make a vnet in a zone of the software-defined network: a network a guest's card goes on by its name, as on a bridge. |
| `sdn_vnet_update` | `--enable-write` | Change a vnet of the software-defined network by PVE's names for its settings: its tag, alias, and whether guests may tag their own VLANs. |
| `sdn_vnet_delete` | `--enable-delete` | Remove a vnet of the software-defined network that has no subnet; it goes from the nodes once sdn_apply, and a guest's card on it loses that network. |
| `sdn_subnet_create` | `--enable-write` | Give a vnet of the software-defined network a subnet: its addresses, the gateway, whether the node passes guests' traffic out as its own, and the ranges handed out by DHCP. |
| `sdn_subnet_update` | `--enable-write` | Change a subnet of the software-defined network by PVE's names for its settings: the gateway, whether the node passes guests' traffic out as its own, and the ranges handed out by DHCP. |
| `sdn_subnet_delete` | `--enable-delete` | Remove a subnet from a vnet of the software-defined network; it goes from the nodes once sdn_apply, with the addresses it handed out. |
| `sdn_apply` | `--enable-write` | Put the changes made to the software-defined network on every node: each node's networks and routing are reloaded with its parts as they are now set. |
| `sdn_controller_create` | `--enable-write` | Make a controller of the software-defined network, which routes between the nodes for EVPN zones, or out of the cluster. |
| `sdn_controller_update` | `--enable-write` | Change a controller of the software-defined network by PVE's names for its settings, or give it a new secret from a file. |
| `sdn_controller_delete` | `--enable-delete` | Remove a controller of the software-defined network, from the nodes once sdn_apply; PVE refuses one a zone or another part still uses, and says which. |
| `sdn_ipam_create` | `--enable-write` | Make a IPAM of the software-defined network, which keeps the addresses a zone hands out, PVE checking it can reach a NetBox or phpIPAM server first. |
| `sdn_ipam_update` | `--enable-write` | Change a IPAM of the software-defined network by PVE's names for its settings, or give it a new secret from a file. |
| `sdn_ipam_delete` | `--enable-delete` | Remove a IPAM of the software-defined network, at once; PVE refuses one a zone or another part still uses, and says which. |
| `sdn_dns_create` | `--enable-write` | Make a DNS server of the software-defined network, which a zone registers its guests' names with, PVE checking it can reach it first. |
| `sdn_dns_update` | `--enable-write` | Change a DNS server of the software-defined network by PVE's names for its settings, or give it a new secret from a file. |
| `sdn_dns_delete` | `--enable-delete` | Remove a DNS server of the software-defined network, at once; PVE refuses one a zone or another part still uses, and says which. |
| `sdn_fabric_create` | `--enable-write` | Make a fabric of the software-defined network, which routes the nodes' own network between them; sdn_fabric_node_set adds each node to it. |
| `sdn_fabric_update` | `--enable-write` | Change a fabric of the software-defined network by PVE's names for its settings, or give it a new secret from a file. |
| `sdn_fabric_delete` | `--enable-delete` | Remove a fabric of the software-defined network, from the nodes once sdn_apply; PVE refuses one a zone or another part still uses, and says which. |
| `sdn_fabric_node_set` | `--enable-write` | Add a node to a fabric of the software-defined network, or change how it is in it: its address there and the cards it routes the fabric over. |
| `sdn_fabric_node_delete` | `--enable-delete` | Take a node out of a fabric of the software-defined network; it stops routing the fabric once sdn_apply. |
| `sdn_prefix_list_set` | `--enable-write` | Make a prefix list of the software-defined network, the address ranges a route map or a fabric matches routes against, or give one these entries in place of its own. |
| `sdn_prefix_list_delete` | `--enable-delete` | Remove a prefix list of the software-defined network, from the nodes once sdn_apply; PVE refuses one a route map or fabric still uses, and says which. |
| `sdn_route_map_set` | `--enable-write` | Make or replace an entry of a route map of the software-defined network, which a controller runs routes through: what it matches, whether it takes or drops them, and what it sets on those it takes. |
| `sdn_route_map_delete` | `--enable-delete` | Remove an entry of a route map of the software-defined network, or every entry and so the route map, from the nodes once sdn_apply. |
| `sdn_ip_list` | nothing | List the addresses PVE's own IPAM holds in the software-defined network: those handed to guests' cards, those held for a card by its MAC address, and each subnet's gateway. |
| `sdn_ip_set` | `--enable-write` | Hold an address of a vnet for a card, by its MAC address, so DHCP always hands it that one. |
| `sdn_ip_delete` | `--enable-delete` | Free an address PVE's IPAM holds on a vnet, whether held for a card or handed to a guest; a gateway is refused. |
| `sdn_status` | nothing | Show how the software-defined network is on a node: each zone there, and on asking a zone's vnets and bridges, what an EVPN zone or vnet has learned, or a fabric's cards, neighbours and routes. |
| `sdn_rollback` | `--enable-delete` | Throw away every change to the software-defined network that waits for sdn_apply, so its settings are again as on the nodes. |
| `sdn_unlock` | `--enable-write` | Free the software-defined network's settings when a program locked them and did not let go, which stops every change with "invalid lock token". |

## replication

| tool | needs | what it does |
|---|---|---|
| `replication_list` | nothing | List the replication jobs that copy guests' disks to another node on a schedule, so a guest can start there from its last copy: each with its schedule, when it last copied and runs next, and why its last run failed. |
| `replication_create` | `--enable-write` | Make a replication job copying a guest's disks to another node on a schedule; its disks must be on storage that can copy them so, as ZFS. |
| `replication_update` | `--enable-write` | Change a replication job's schedule, its speed limit or comment, or pause it, by PVE's names for them. |
| `replication_delete` | `--enable-delete` | Remove a replication job, and unless kept the copy of the guest's disks on the other node; PVE does it on the job's next run, within a minute. |
| `replication_run` | `--enable-write` | Run a replication job now rather than at its next time, as before moving a guest, and wait for it to end. |

## firewall

| tool | needs | what it does |
|---|---|---|
| `firewall_get` | nothing | Describe one of PVE's firewalls: the cluster's, a node's, a guest's, a vnet's or a security group's. |
| `firewall_log` | nothing | Show what a node's or guest's firewall logged: the traffic it let through or stopped, for rules and settings that log. |
| `firewall_options_set` | `--enable-write` | Change a firewall's settings by PVE's names: turn it on or off, or say what it does with what no rule matches. |
| `firewall_rule_add` | `--enable-write` | Add a rule to a firewall or security group, at the top unless placed: what traffic it matches, by direction, addresses, protocol and ports or a ready-made macro, and whether it is let through. |
| `firewall_rule_update` | `--enable-write` | Change a firewall rule by its place, by PVE's names for its settings, turn it on or off, or move it up or down; rules are tried in order. |
| `firewall_rule_delete` | `--enable-delete` | Remove a firewall rule by its place; the rules below it move up one. |
| `firewall_alias_set` | `--enable-write` | Name an address or network on the cluster's firewall or a guest's, for rules to take by name; an alias of that name is changed to it. |
| `firewall_alias_delete` | `--enable-delete` | Remove an alias from the cluster's firewall or a guest's; PVE refuses while a rule takes it. |
| `firewall_ipset_set` | `--enable-write` | Make or change an IP set on the cluster's firewall or a guest's: a set of addresses and networks rules take as +name, with entries added and taken out. |
| `firewall_ipset_delete` | `--enable-delete` | Remove an IP set and its entries from the cluster's firewall or a guest's; it is refused while a rule takes it. |
| `firewall_group_create` | `--enable-write` | Make a security group on the cluster's firewall: rules kept together, which firewall_rule_add fills with group and a rule of type group takes up on any firewall. |
| `firewall_group_delete` | `--enable-delete` | Remove an empty security group from the cluster's firewall; one holding rules is refused, as firewall_rule_delete removes them, and PVE refuses while a rule takes it up. |

## access

| tool | needs | what it does |
|---|---|---|
| `user_list` | nothing | List who may sign in to PVE: each user with its realm, whether it is enabled and when it expires, its groups, and the API tokens programs sign in with as it. |
| `user_create` | `--enable-write` | Add a user who may sign in to PVE, with its groups and when it expires, and for the pve realm its password from a file. |
| `user_update` | `--enable-write` | Change a user: its email and names, its groups, when it expires, whether it may sign in, or unlock its second factor. |
| `user_password` | `--enable-write` | Set a user's password from a file, for the pve realm or a node's Linux user of the pam realm; the old one stops working. |
| `user_delete` | `--enable-delete` | Remove a user, with its API tokens, its place in its groups and the roles given it; it can no longer sign in. |
| `token_create` | `--enable-write` | Make an API token a program signs in with as a user, its secret written to a new file only its owner can read and never answered. |
| `token_update` | `--enable-write` | Change an API token: whether it may do only what it is given, when it expires, its comment, or make it a new secret, written to a new file and never answered, which stops the old one working. |
| `token_delete` | `--enable-delete` | Remove an API token, with the roles given it; a program signing in with it is refused from then on. |
| `tfa_list` | nothing | List the second factors users sign in with besides their password: authenticator apps, security keys, one-time recovery keys and YubiKeys, each with what tfa_delete takes to remove it. |
| `tfa_add` | `--enable-write` | Give a user one-time recovery keys, for when their app or security key is lost, written to a new file only its owner can read and never answered. |
| `tfa_delete` | `--enable-delete` | Remove a user's second factor, as for an app or key that was lost; with none left, signing in asks for the password alone. |
| `group_list` | nothing | List the groups of users, which are given roles together, each with its members. |
| `group_create` | `--enable-write` | Make a group of users, which acl_grant gives roles to together, and put users in it. |
| `group_update` | `--enable-write` | Change a group's comment, or put users in it and take them out; users taken out stay users. |
| `group_delete` | `--enable-delete` | Remove a group and the roles given it; its members stay users, without what the group gave them. |
| `role_list` | nothing | List the roles acl_grant gives, each with the privileges it holds: those PVE comes with, such as Administrator and PVEVMUser, and those made here. |
| `role_create` | `--enable-write` | Make a role from privileges by PVE's names, for acl_grant to give. |
| `role_update` | `--enable-write` | Change the privileges a role made here holds: all of them at once, or some added and taken away. |
| `role_delete` | `--enable-delete` | Remove a role made here, and with it every place it was given; a role PVE comes with is never removed. |
| `acl_list` | nothing | List who may do what where: each role given to a user, group or API token on a path, and whether it covers what is below. |
| `acl_grant` | `--enable-write` | Give users, groups or API tokens roles on part of the cluster: all of it at /, or a guest, storage, pool, node or network zone, and by default what is below it. |
| `acl_revoke` | `--enable-delete` | Take roles on a path away from users, groups or API tokens; what they hold elsewhere stays. |
| `realm_list` | nothing | List the realms users sign in from: the nodes' Linux users (pam), PVE's own (pve), and any LDAP or Active Directory server or OpenID provider, each with its settings. |
| `realm_create` | `--enable-write` | Add a realm users sign in from: an LDAP or Active Directory server, or an OpenID provider. |
| `realm_update` | `--enable-write` | Change a realm's settings by PVE's names, make it the one the sign-in page offers first, or give it a new password or key from a file. |
| `realm_delete` | `--enable-delete` | Remove a realm made here, an LDAP or Active Directory server or an OpenID provider; its users can no longer sign in. |
| `realm_sync` | `--enable-write` | Bring an LDAP or Active Directory realm's users and groups in from its server, and say what goes for those gone from it. |
| `realm_sync_job_list` | nothing | List the jobs that bring an LDAP or Active Directory realm's users and groups in from its server on a schedule, with when each last ran and runs next. |
| `realm_sync_job_create` | `--enable-write` | Make a job that brings an LDAP or Active Directory realm's users and groups in from its server on a schedule, as realm_sync does once. |
| `realm_sync_job_update` | `--enable-write` | Change a realm sync job: when it runs, what it brings in, what goes for users gone from the server, or switch it off and on. |
| `realm_sync_job_delete` | `--enable-delete` | Remove a realm sync job; the users and groups it brought in stay. |
| `user_permissions` | nothing | Say what a user or token may do, and where, as PVE works it out from every role given to it and its groups on each path and above it. |

## monitor

| tool | needs | what it does |
|---|---|---|
| `metric_server_list` | nothing | List the servers the cluster sends its numbers to, how busy its nodes, guests and storages are: Graphite, InfluxDB and OpenTelemetry ones, with their settings. |
| `metric_server_create` | `--enable-write` | Have the cluster send its numbers to a Graphite, InfluxDB or OpenTelemetry server; an InfluxDB token is read from a file and never answered. |
| `metric_server_update` | `--enable-write` | Change a metric server's settings by PVE's names, pause it, or give it a new token from a file. |
| `metric_server_delete` | `--enable-delete` | Stop sending the cluster's numbers to a metric server and forget it; what it holds already stays there. |
| `notification_target_list` | nothing | List where the cluster's notifications can go, of backups, replication, fencing and updates: mail sent by the node or through a mail server, a Gotify server, or a webhook, with their settings. |
| `notification_target_create` | `--enable-write` | Add somewhere the cluster's notifications can go: mail sent by the node or through a mail server, a Gotify server, or a webhook. |
| `notification_target_update` | `--enable-write` | Change a notification target's settings by PVE's names, pause it, or give it a new password, token or secret from a file. |
| `notification_target_delete` | `--enable-delete` | Remove a notification target made here; one PVE comes with is never removed. |
| `notification_target_test` | `--enable-write` | Send a test notification to a target, to see that its settings work: mail is handed on, or the Gotify server or webhook answers. |
| `notification_matcher_list` | nothing | List what says which of the cluster's notifications go where: each matcher's targets, and the severities, fields and times it matches. |
| `notification_matcher_create` | `--enable-write` | Say which of the cluster's notifications go to which targets: by severity, by their fields, as backups alone, and by the time they are sent. |
| `notification_matcher_update` | `--enable-write` | Change which notifications a matcher sends where, by PVE's names for its settings, or pause it. |
| `notification_matcher_delete` | `--enable-delete` | Remove a notification matcher made here; what it matched goes nowhere through it from then on. |

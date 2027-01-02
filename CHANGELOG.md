# Changelog

## Unreleased

### Added

- **Signed releases**, each with a record of how it was built. `gh attestation verify` checks a download.

### Changed

- **A release needs a signed tag.** One made without `git tag -s` stops before anything is built.

## 0.1.0 (2026-12-29)

### Added

- **Reads a Proxmox VE cluster.** Its nodes, guests, storage, backup jobs, backups and tasks, for Proxmox VE 9.
- **Audits it.** `audit_all` finds nodes down, storage full, failing disks, certificates and tokens running out, guests not backed up and failed tasks.
- **Asks before a change.** With `--ask` beside `--enable-write`, each tool that changes or deletes asks you first.
- **Makes guests, pools and backup jobs.** Create, copy, change and remove them; `password_file` keeps a password out of the chat.
- **Changes guests when allowed.** Start, stop, snapshot and back up guests; `dry_run` shows what would happen, and removing needs `confirm`.
- **Pauses, hibernates and resets guests.** `guest_suspend` with `to_disk` saves the memory; `guest_resume` brings it back.
- **Imports a virtual machine.** `guest_import` makes one from an OVA file or an ESXi host.
- **Remakes a machine's cloud-init drive.** `guest_cloudinit_get` shows what waits; `guest_cloudinit_update` puts it on the drive.
- **Makes and grows a cluster.** `cluster_create`, `cluster_join` and `cluster_node_remove`, on the networks `links` names, with root's password from `--root-password-file`.
- **Sets up high availability.** Choose which guests it restarts or moves and where they run, or hold it off.
- **Sets up the software-defined network.** Zones, vnets, subnets, controllers, IPAMs, DNS, fabrics and route filters; `sdn_apply` previews and applies, `sdn_rollback` undoes.
- **Changes the cluster's shared settings.** `cluster_options_set` sets or removes any of them by PVE's name.
- **Manages who can do what.** Users, groups, roles, tokens, realms and second factors; secrets go to and from files, never the chat.
- **Sets up the firewall.** Rules, aliases, IP sets and security groups, for the cluster, a node, a guest or a vnet.
- **Replicates a guest's disks to another node.** `replication_run` copies them now.
- **Sends metrics and notifications.** Metric servers, notification targets and what goes to each; `notification_target_test` sends one.
- **Runs the nodes.** Network, settings, services, updates, logs, certificates, disks and power, from `--toolsets nodes,disks,hardware`.
- **Says what an update changes.** `node_updates` reads changelogs; `node_update_history` lists past upgrades with their output.
- **Sets a node's subscription key.** `node_subscription_set` reads it from a file.
- **Reads more of the cluster.** A backup job's disks, a replication job's log, corosync's links, and what a firewall rule can name.
- **Handles any storage and every backup.** Add any kind, download to it, restore, prune and read a backup; grow and move a guest's disks.
- **Moves guests between nodes.** `guest_migrate` moves a running machine while it runs, or a container by restarting it.
- **Adds a Proxmox Backup Server as storage.** `storage_add_pbs` takes the datastore and token pbs-mcp makes; `storage_remove` takes one out.
- **Answers whether a guest's backup landed.** `guest_backups` names each backup as a Proxmox Backup Server does, for pbs-mcp to check.
- **One settings file, in your home folder.** `~/.pve-mcp` holds any setting; `--config` names another.
- **How much is logged is a setting.** `--log`, `PVE_LOG` or `LOG` in the settings file.
- **A name in the settings file that is no setting stops the start.** It is named with the file, never its value.
- **A Go client for the whole API.** `sdk/pve`, made from PVE's own description, with each mistake in it put right.

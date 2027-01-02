# pve-mcp - a Proxmox VE MCP server, CLI and Go SDK

[![GitHub release](https://img.shields.io/github/v/release/katbyte/pve-mcp?color=blueviolet)](https://github.com/katbyte/pve-mcp/releases/latest)
[![Go Version](https://img.shields.io/github/go-mod/go-version/katbyte/pve-mcp?color=00ADD8)](https://github.com/katbyte/pve-mcp/blob/main/go.mod)
![build](https://github.com/katbyte/pve-mcp/actions/workflows/build.yaml/badge.svg)
![tests](https://github.com/katbyte/pve-mcp/actions/workflows/pr-tests.yaml/badge.svg)
![acceptance](https://github.com/katbyte/pve-mcp/actions/workflows/pr-acceptance.yaml/badge.svg)
![lint](https://github.com/katbyte/pve-mcp/actions/workflows/pr-golangci-lint.yaml/badge.svg)
[![coverage](https://img.shields.io/endpoint?url=https://raw.githubusercontent.com/katbyte/pve-mcp/badges/coverage.json)](https://github.com/katbyte/pve-mcp/actions/workflows/coverage.yaml)

An [MCP](https://modelcontextprotocol.io) server, CLI and Go SDK for looking after a [Proxmox VE](https://www.proxmox.com/en/products/proxmox-virtual-environment/overview) cluster from Claude Code, Claude Desktop, or any other MCP client.

**This is being built.** What works today is a typed Go client with a method for every API call, a canned PVE to test against, and an MCP server that reads the cluster's nodes, guests, storage, backups and tasks, audits them, makes, copies, changes and removes guests, pools and backup jobs, starts, stops, snapshots, backs up and moves guests, makes a cluster and adds or removes its nodes, sets up high availability, the software-defined network, the firewall and replication, manages users, roles and their tokens, sends metrics and notifications, runs the nodes' network, settings, services, updates, certificates and disks, adds storage of any kind, and restores and prunes backups.

**Detection is code, correction is judgment.** The audits only report what is wrong. Nothing is changed unless a separate tool is asked to change it.

**It pairs with [pbs-mcp](https://github.com/katbyte/pbs-mcp).** pbs-mcp makes a datastore and a token on the backup server, and `storage_add_pbs` adds it to PVE. A guest's backups are named as Proxmox Backup Server names them, so an agent with both servers can answer "did this guest's backup land, and was it checked".

## Install

Take a binary from [the releases](https://github.com/katbyte/pve-mcp/releases), run the image `ghcr.io/katbyte/pve-mcp`, or build it with `make install`. It needs Proxmox VE 9.

Every release is signed with cosign and carries a record of how it was built. To check a download, or the image:

```bash
gh attestation verify pve-mcp_*_linux_amd64.tar.gz --repo katbyte/pve-mcp
gh attestation verify oci://ghcr.io/katbyte/pve-mcp:latest --repo katbyte/pve-mcp
```

## Quick start

Make an API token (Datacenter, Permissions, API Tokens) and give it the `PVEAuditor` role on `/`. A token with privilege separation needs the role itself; one without has its user's.

```bash
export PVE_SERVER=pve1.example.net
export PVE_TOKEN='mcp@pve!read=...'   # as PVE shows it: user@realm!name=secret
export PVE_FINGERPRINT=...            # the node's certificate: System, Certificates
pve-mcp info
```

Register the server with Claude Code. It only reads unless `--enable-write` is given.

```bash
claude mcp add pve -e PVE_SERVER=pve1.example.net -e PVE_TOKEN=... -e PVE_FINGERPRINT=... -- pve-mcp serve
```

## What is here

| | |
|---|---|
| `sdk/pve` | a typed client with a method for every API call, generated from PVE's own description |
| `sdk/pvetest` | a canned PVE for tests, which holds every request to that description |
| `tools` | the MCP tools, and which of them a session gets |
| `pve-mcp serve` | the MCP server, over stdio or HTTP |
| `pve-mcp tools` | lists the tools the flags would load, with no PVE |
| `pve-mcp info` | checks an address, a certificate and a token |

## Toolsets

A session loads `core` and `audit` unless `--toolsets` names others, or `all`. It only reads until `--enable-write` is given, and removes nothing until `--enable-delete` is given as well. With `--ask` beside them, each of those tools asks you before it changes anything. Every write takes `dry_run`; removing anything, or going back to a snapshot, needs `confirm`. [Tools](docs/tools.md) lists every tool.

| toolset | what it covers |
|---|---|
| `core` | which PVE this is, its nodes, guests and storage, and its tasks |
| `audit` | what is wrong, from every audit below |
| `backups` | the backup jobs, made, changed and removed, a guest's backups, a backup taken now, read, restored and pruned |
| `guests` | guests started, shut down, stopped, paused, reset and moved, many at once, their agent asked, and their snapshots |
| `provision` | guests made, copied, imported, changed and removed, their disks grown and moved, cloud-init, container templates, and pools |
| `storage` | storage of any kind added, changed and taken out, what a server offers, files downloaded, and what a storage holds |
| `tasks` | a running task stopped |
| `nodes` | a node's network, settings, services, updates and their history, subscription, logs, certificates and history, rebooted, shut down or woken |
| `hardware` | a node's devices and processors, devices and folders mapped for the cluster, and CPU models |
| `disks` | a node's own disks and their health, made into LVM, a folder or a ZFS pool, and wiped |
| `cluster` | a cluster made, nodes added and removed, the settings the whole cluster shares, its log, and a schedule checked |
| `ha` | high availability: the guests it looks after, its rules of where they run, and holding it off |
| `sdn` | the software-defined network: zones, vnets, subnets, controllers, IPAMs, DNS, fabrics, route filters and fixed addresses, applied or thrown away |
| `replication` | copies of a guest's disks kept on another node, and a copy made now |
| `firewall` | the cluster's, a node's, a guest's and a vnet's firewall: rules, aliases, IP sets, security groups and the log |
| `access` | users, groups, roles and who has them where, API tokens, realms, their sync jobs and second factors |
| `monitor` | where metrics go, and where notifications go and which go where |

## Audits

Each audit only reports, and changes nothing. [Audits](docs/audits.md) has every rule.

| audit | what it catches |
|---|---|
| `audit_all` | every audit below at once: where to start |
| `audit_nodes` | lost quorum, a node down, a root disk or memory nearly full, a certificate running out, a service of PVE's stopped, a disk failing or worn, a ZFS pool not well, updates waiting |
| `audit_storage` | storage a node cannot reach, storage nearly full |
| `audit_backups` | a guest no job takes, one with no backup or an old one, a backup that failed its check, a job switched off or with nowhere to write |
| `audit_guests` | a guest left locked, one high availability gave up on, one set to start that is stopped, an old snapshot, replication failing |
| `audit_tasks` | a backup or other task that failed, a task running far too long |
| `audit_access` | a user or token run out or near its end, a user locked out |

## Settings

| flag | environment | what it is |
|---|---|---|
| `--server` | `PVE_SERVER` | any node of the cluster: `pve1.example.net`, port 8006 unless given |
| `--token` | `PVE_TOKEN` | the API token, `user@realm!name=secret` |
| `--token-file` | `PVE_TOKEN_FILE` | a file holding the token, in place of `--token` |
| `--root-password-file` | `PVE_ROOT_PASSWORD_FILE` | a file holding root@pam's password, for making a cluster and adding or removing nodes |
| `--fingerprint` | `PVE_FINGERPRINT` | the SHA-256 fingerprint of the node's certificate |
| `--ca-file` | `PVE_CA_FILE` | the authority that signed the node's certificate |
| `--skip-certificate-check` | `PVE_SKIP_CERTIFICATE_CHECK` | take whatever certificate the node shows |
| `--enable-write` | `PVE_ENABLE_WRITE` | load the tools that change something |
| `--enable-delete` | `PVE_ENABLE_DELETE` | load the tools that delete too; needs `--enable-write` |
| `--ask` | `PVE_ASK` | ask you before each call of a tool the two above load |
| `--toolsets` | `PVE_TOOLSETS` | which groups of tools to load; `all` for every one |
| `--allow-tools`, `--deny-tools` | `PVE_ALLOW_TOOLS`, `PVE_DENY_TOOLS` | add or take away tools by name |
| `--listen` | `PVE_LISTEN` | serve over HTTP on this address, in place of stdio |
| `--auth-token` | `PVE_AUTH_TOKEN` | the token an HTTP client must send |
| `--allow-no-auth` | `PVE_ALLOW_NO_AUTH` | serve HTTP with no token, to anyone who can reach the port |
| `--config` | `PVE_CONFIG` | read settings from this file, in place of `~/.pve-mcp` |
| `--log` | `PVE_LOG` | how much to log: `info`, `debug` or `trace` |

Any setting can also go in `~/.pve-mcp`, one `NAME=value` a line, such as `TOKEN_FILE=/etc/pve.token`. A name there that is no setting stops the start.

[Connecting](docs/connecting.md) covers certificates, tokens and root's password.

## Use it from Go

```go
tls, err := httpc.Certificate{Fingerprint: fingerprint}.TLS()
if err != nil {
	return err
}
c, err := pve.Connect("pve1.example.net", token, client.WithTLS(tls))
if err != nil {
	return err
}

guests, err := c.GetClusterResources(ctx, pve.GetClusterResourcesOptions{Type: "vm"})
```

[The Go client](docs/sdk.md) covers what PVE's description gets wrong and how the client puts it right.

## How this is built

- I set the design, the scope and the rules, and decide what stays.
- The client is generated with [pandorest](https://github.com/katbyte/pandorest) from PVE's own description of its API. Where a real PVE answers otherwise, a named fix says so, with the live test that found it.
- The live tests run against a real PVE in a virtual machine, installed by Proxmox's own installer and started clean for every run. The tools get a machine of their own and make their test data through the tools, and every tool must answer in that run or it fails.
- CI runs build, unit tests with the race detector and as a 32-bit build, the live tests, golangci-lint, CodeQL, govulncheck, a Trivy scan of the binary, zizmor, actionlint, yamllint, shellcheck, typos, markdownlint, and a check of the vendored dependencies.

## More

- [Tools](docs/tools.md), [Audits](docs/audits.md), [Connecting](docs/connecting.md), [The Go client](docs/sdk.md), [Development](docs/development.md)
- [What PVE's description gets wrong](api-defs/README.md)
- [Contributing](CONTRIBUTING.md) and [the changelog](CHANGELOG.md)

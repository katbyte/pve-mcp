# Audits

Each audit only reports. Nothing is changed by one. Every finding has a severity, a one-word check, what it is about, and a sentence saying what it means.

- **critical**: a guest is down, or its data is at risk.
- **warning**: it will be, if left.
- **notice**: worth knowing, and harming nothing yet.

`checked` says how many things an audit looked at. No findings beside nothing checked means there was nothing to look at, not that all is well.

## audit_all

Runs every audit below at its usual limits and answers one list, the gravest first, counted by audit and severity. Start here, then run one audit with its own limits.

## audit_nodes

| check | severity | found when |
|---|---|---|
| `not_quorate` | critical | the cluster has lost quorum: no guest can be started, stopped or changed |
| `node_offline` | critical | a node does not answer the rest of the cluster |
| `root_full` | warning | a node's root file system is past `root_percent`, 90 unless given |
| `memory_full` | warning | a node's memory in use is past `memory_percent`, 95 unless given |
| `certificate_expired` | critical | a certificate a node serves has run out |
| `certificate_expiring` | warning | it runs out within 21 days |
| `disk_failing` | critical | a node's disk fails its own check |
| `disk_worn` | warning | an SSD has 10% or less of its life left |
| `pool_degraded` | critical | a ZFS pool is not well |
| `service_down` | warning | one of PVE's own services is set to run and is stopped |
| `updates_waiting` | notice | a node has updates, as of when it last looked |

## audit_storage

Looks at each storage on each node that uses it.

| check | severity | found when |
|---|---|---|
| `storage_unreachable` | critical | a node cannot reach a storage that holds guests' disks |
| `storage_unreachable` | warning | a node cannot reach a storage that holds only backups, images or templates |
| `storage_full` | critical | a storage is 95% full or more |
| `storage_full` | warning | a storage is past `percent`, 85 unless given |

## audit_backups

| check | severity | found when |
|---|---|---|
| `guest_never_backed_up` | critical | a guest has no backup anywhere, and no enabled job takes it |
| `guest_no_backup` | critical | a job takes a guest, and it has no backup anywhere |
| `backup_verify_failed` | critical | a backup on a Proxmox Backup Server failed its last check |
| `job_storage_missing` | critical | a job writes to a storage the cluster does not have |
| `job_storage_disabled` | critical | a job writes to a storage that is switched off |
| `job_storage_no_backups` | critical | a job writes to a storage not set to hold backups |
| `guest_not_in_job` | warning | no enabled job takes a guest, and its newest backup was taken by hand |
| `backup_old` | warning | a guest's newest backup is older than `hours`, 48 unless given |
| `job_disabled` | notice | a job is switched off |

A template is not a running guest, and is not asked to be backed up.

## audit_guests

| check | severity | found when |
|---|---|---|
| `ha_error` | critical | high availability could not run a guest and gave up on it |
| `guest_locked` | warning | a guest is locked, by a backup, a migration or a task that never let go |
| `onboot_stopped` | warning | a guest set to start with its node is stopped |
| `replication_failing` | warning | a replication job that is switched on failed its last run |
| `snapshot_old` | notice | a snapshot is older than `snapshot_days`, 30 unless given |

## audit_tasks

Looks back `hours`, 24 unless given, on every node that is up.

| check | severity | found when |
|---|---|---|
| `backup_failed` | critical | a backup task failed |
| `task_failed` | warning | any other task failed |
| `task_long` | warning | a task has run longer than `running_hours`, 12 unless given |
| `tasks_unread` | warning | PVE could not reach a node that is up, so its tasks were not read |

## audit_access

A user switched off is left alone.

| check | severity | found when |
|---|---|---|
| `user_expiring` | warning | a user stops working within `days`, 30 unless given |
| `token_expiring` | warning | an API token does |
| `user_locked` | warning | a user's second factor is locked after too many wrong tries |
| `user_expired` | notice | a user has stopped working |
| `token_expired` | notice | an API token has |

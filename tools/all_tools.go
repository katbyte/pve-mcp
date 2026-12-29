// Package tools defines the MCP tools pve-mcp serves, split by what they act on (server.go, guest.go, ...). Tools are named resource first (node_*,
// guest_*, storage_*, backup_*, task_*, audit_*) so they group by what they act on.
//
// Every tool is registered through add with a kind: read tools never change what the cluster holds, write tools do and are only registered with
// --enable-write, and delete tools remove what cannot be put back and are only registered with --enable-delete as well. --ask beside those has each
// call of a tool they let in ask the person at the client first. A session reads until it is told it may do more: a cluster runs everything else, and a
// wrong change stops it. --toolsets picks the groups a session needs, and --allow-tools and --deny-tools narrow them further.
package tools

import (
	"context"
	"crypto/tls"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Options controls which tools are registered.
type Options struct {
	// EnableWrite registers the tools that change something. Off unless the operator opts in: with nothing said, a session can only read.
	EnableWrite bool
	// EnableDelete registers the tools that delete. A delete is a change, so it needs EnableWrite too, and is refused without it rather than quietly
	// registering nothing.
	EnableDelete bool
	// Toolsets, when set, limits registration to the named groups (see Toolsets). Core is always included, so a set can be asked for on its own.
	// Allow adds to them and Deny takes away.
	Toolsets []string
	// Allow asks for tools by name: exact names, a pattern with one "*" at either end (guest_*, *_list), or the essential preset. Beside Toolsets it
	// adds to them; on its own it is only the tools it names. It lets nothing past EnableWrite or EnableDelete.
	Allow []string
	// Deny takes matching tools out of whatever Toolsets and Allow asked for: it is how a toolset is narrowed.
	Deny []string
	// Ask has each call of a write or delete tool that EnableWrite and EnableDelete let in wait for the person at the client to say yes; it loads
	// nothing more. A client that cannot ask its user is refused the call. Without EnableWrite there is nothing to ask about, and it is refused.
	Ask bool
	// Root is root's password, for what PVE lets only root do, signed in with a password: making a cluster, adding a node to one and removing one.
	// Without it those tools refuse, saying how to give it.
	Root *Root
}

// Root is root's password, and the address and certificate check of the node the tools were given, which root signs in at.
type Root struct {
	Password string
	Server   string
	Trust    *tls.Config
}

// Toolsets group the tools by the job someone is doing, so a client loads the part it needs and not all of them: every tool's definition is spent
// from a client's context before anyone asks a question.
//
// "all" is every tool, which is what the package registers when no toolset is asked for; the binary defaults to core and audit instead (see
// cli.DefaultToolsets). --toolsets also takes a resource family, every tool with that prefix ("guest" for guest_*), read off the tools themselves.
//
// Every tool belongs to exactly one set (TestEveryToolIsInExactlyOneToolset proves it), and core comes along with whatever else is asked for.
var Toolsets = map[string][]string{
	// enough to know which cluster this is, what runs where, where it is kept and what has been happening: the base every other set assumes
	mcpregistry.Core: {
		"server_info", "node_list", "node_get", "guest_list", "guest_get", "storage_list", "task_list", "task_get", "task_log",
	},
	// find what is wrong: each audit only reports, and changes nothing
	"audit": {
		"audit_all", "audit_access", "audit_backups", "audit_storage", "audit_guests", "audit_nodes", "audit_tasks",
	},
	// what keeps the guests safe: the backup jobs, the backups each guest has, taking one now, making and changing the jobs, what a backup holds, restoring it, and pruning
	"backups": {
		"backup_job_list", "backup_job_get", "guest_backups", "backup_run", "backup_job_create", "backup_job_update", "backup_job_delete", "backup_config", "guest_restore", "backup_prune",
	},
	// make guests and take them away: from a container template or as a copy, their settings, cloud-init and disks, templates of them, and the pools that group them
	"provision": {
		"template_list", "template_download", "guest_create", "guest_clone", "guest_config_set", "guest_disk_resize", "guest_disk_move", "guest_template_convert", "guest_delete",
		"guest_import", "guest_cloudinit_get", "guest_cloudinit_update", "pool_list", "pool_get", "pool_create", "pool_set", "pool_delete",
	},
	// run the guests: start, stop, pause and move them, many at once too, ask their agent, and take, note, go back to and remove their snapshots
	"guests": {
		"guest_agent", "guest_bulk", "guest_snapshot_list", "guest_start", "guest_shutdown", "guest_stop", "guest_reboot", "guest_suspend", "guest_resume", "guest_reset", "guest_migrate", "guest_snapshot_create", "guest_snapshot_update", "guest_snapshot_rollback", "guest_snapshot_delete",
	},
	// storage of any kind: what it holds, adding, changing and taking it out, finding what a server offers, downloading to it, and its files
	"storage": {
		"storage_content", "storage_scan", "storage_add", "storage_add_pbs", "storage_update", "storage_download", "storage_volume_update", "storage_volume_delete", "storage_remove",
	},
	// stop a task that is running
	"tasks": {
		"task_stop",
	},
	// make a cluster, add nodes to it and remove them, the settings the whole cluster shares, its log, and checking a schedule
	"cluster": {
		"cluster_get", "cluster_create", "cluster_join", "cluster_node_remove", "cluster_options_get", "cluster_options_set", "cluster_log", "schedule_check",
	},
	// high availability: the guests it restarts or moves when their node fails, the rules of where they run, and holding it off
	"ha": {
		"ha_status", "ha_resource_list", "ha_resource_add", "ha_resource_update", "ha_resource_remove", "ha_rule_list", "ha_rule_create", "ha_rule_update", "ha_rule_delete", "ha_disarm", "ha_arm",
	},
	// the software-defined network: zones, the vnets in them that guests' cards go on, their subnets, the parts that route and keep addresses, and
	// putting changes on the nodes or throwing them away
	"sdn": {
		"sdn_list", "sdn_zone_create", "sdn_zone_update", "sdn_zone_delete", "sdn_vnet_create", "sdn_vnet_update", "sdn_vnet_delete", "sdn_subnet_create", "sdn_subnet_update", "sdn_subnet_delete", "sdn_apply",
		"sdn_controller_create", "sdn_controller_update", "sdn_controller_delete", "sdn_ipam_create", "sdn_ipam_update", "sdn_ipam_delete", "sdn_dns_create", "sdn_dns_update", "sdn_dns_delete",
		"sdn_fabric_create", "sdn_fabric_update", "sdn_fabric_delete", "sdn_fabric_node_set", "sdn_fabric_node_delete", "sdn_prefix_list_set", "sdn_prefix_list_delete", "sdn_route_map_set", "sdn_route_map_delete",
		"sdn_ip_list", "sdn_ip_set", "sdn_ip_delete", "sdn_status", "sdn_rollback", "sdn_unlock",
	},
	// who may do what: users, groups, roles and where they hold them, API tokens, realms and their sync jobs, and second factors
	"access": {
		"user_list", "user_create", "user_update", "user_password", "user_delete", "token_create", "token_update", "token_delete", "tfa_list", "tfa_add", "tfa_delete",
		"group_list", "group_create", "group_update", "group_delete", "role_list", "role_create", "role_update", "role_delete", "acl_list", "acl_grant", "acl_revoke",
		"realm_list", "realm_create", "realm_update", "realm_delete", "realm_sync", "realm_sync_job_list", "realm_sync_job_create", "realm_sync_job_update", "realm_sync_job_delete",
		"user_permissions",
	},
	// the cluster's, a node's and a guest's firewall: its options, rules, aliases, IP sets and security groups, and its log
	"firewall": {
		"firewall_get", "firewall_log", "firewall_options_set", "firewall_rule_add", "firewall_rule_update", "firewall_rule_delete", "firewall_alias_set", "firewall_alias_delete",
		"firewall_ipset_set", "firewall_ipset_delete", "firewall_group_create", "firewall_group_delete",
	},
	// run the nodes: their network, settings, services, power, updates, logs and certificates, and how busy they and what is on them have been
	"nodes": {
		"node_network_list", "node_network_set", "node_network_delete", "node_network_apply", "node_settings_get", "node_settings_set", "node_service_list", "node_service_control",
		"node_power", "node_maintenance", "node_updates", "node_update_history", "node_updates_refresh", "node_subscription_set", "node_subscription_delete", "node_repository_list", "node_repository_set", "node_journal", "node_access_log",
		"node_certificate_list", "node_certificate_upload", "node_certificate_remove", "node_history", "guest_history", "storage_history",
	},
	// the nodes' devices and processors, devices and folders mapped once for the cluster, and the CPU models made for its virtual machines
	"hardware": {
		"node_hardware", "node_capabilities", "mapping_list", "mapping_create", "mapping_update", "mapping_delete", "cpu_model_list", "cpu_model_create", "cpu_model_update", "cpu_model_delete",
	},
	// a node's own disks: their health, storage made on them, and partitioning and wiping them
	"disks": {"node_disk_list", "node_disk_storage_list", "node_disk_storage_create", "node_disk_storage_delete", "node_disk_initgpt", "node_disk_wipe"},
	// copies of a guest's disks kept on another node, and a copy made now
	"replication": {"replication_list", "replication_create", "replication_update", "replication_delete", "replication_run"},
	// where metrics go, and where notifications go and which go where
	"monitor": {
		"metric_server_list", "metric_server_create", "metric_server_update", "metric_server_delete", "notification_target_list", "notification_target_create", "notification_target_update",
		"notification_target_delete", "notification_target_test", "notification_matcher_list", "notification_matcher_create", "notification_matcher_update", "notification_matcher_delete",
	},
}

// ToolsetOrder is the order a listing shows the sets in: the base first.
var ToolsetOrder = []string{mcpregistry.Core, "audit", "backups", "guests", "provision", "storage", "tasks", "nodes", "hardware", "disks", "cluster", "ha", "sdn", "replication", "firewall", "access", "monitor"}

// EssentialTools is the preset --allow-tools essential asks for: enough to know which cluster this is, what runs on it and what has failed.
var EssentialTools = []string{
	"server_info", "node_list", "guest_list", "task_list",
}

// The kinds a tool is added with, in go-kt's registry's terms: a read tool never changes what the cluster holds, a write tool does, and a delete tool
// removes what cannot be put back.
const (
	readTool   = mcpregistry.Read
	writeTool  = mcpregistry.Write
	deleteTool = mcpregistry.Delete
)

// registry is this application's tools and what they share. Which of them a session gets, and what each tells a client about itself, is go-kt's
// registry's work, so the allow and deny patterns are checked against every tool before any is registered.
type registry struct {
	// pve is the client of the one cluster this process works on, by way of the node it was given
	pve  *pve.Client
	opts Options
	// root is root's password, when it was given
	root *Root
	// tools holds every tool queued, made when the first is (see queued)
	tools *mcpregistry.Registry
	// errorLog is where a handler's panic is logged; nil is the process's log
	errorLog func(format string, args ...any)
}

// toolHints are what a write tool tells a client about itself beyond its kind: additive when it only ever adds, idempotent when calling it again
// with the same arguments changes nothing more. Every write tool has an entry, decided on its own; one missing is marked destructive, and fails
// TestEveryWriteToolIsHinted. Risk is what the person at the client is told when asked whether to run it (--ask), on the question's first line
// beside the tool's name, where the registry's own words would say too little or too much: short, and clear without the description. Every delete
// tool has one.
var toolHints = map[string]mcpregistry.Hints{
	// a guest started again is still running, and one shut down again is still off; a reboot cuts it off for a moment every time
	"guest_start":    {Additive: true, Idempotent: true, Risk: "It stops and removes nothing."},
	"guest_shutdown": {Idempotent: true, Risk: "It stays off until started again."},
	"guest_stop":     {Idempotent: true, Risk: "What the guest has not saved may be lost."},
	"guest_reboot":   {Risk: "It is down while it restarts."},
	// a machine paused or resumed again stays so; a reset cuts it off every time
	"guest_suspend": {Idempotent: true, Risk: "It stops answering until resumed."},
	"guest_resume":  {Idempotent: true, Risk: "It carries on from where it was paused."},
	"guest_reset":   {Risk: "What the machine has not saved may be lost."},
	// a snapshot only adds, and a rollback throws away what changed since it was taken
	"guest_snapshot_create": {Additive: true},
	"guest_snapshot_update": {Idempotent: true, Risk: "What the snapshot says it is for is overwritten."},
	// the drive made again holds the same settings each time
	"guest_cloudinit_update":  {Idempotent: true, Risk: "The machine reads the new settings when it next starts."},
	"guest_snapshot_rollback": {Risk: "What changed since the snapshot is lost."},
	// a backup only adds one, though a storage that keeps a set number may prune the oldest
	"backup_run": {Additive: true},
	// a task stopped is ended, and stopping it again changes nothing
	"task_stop": {Idempotent: true, Risk: "A guest it locked may stay locked."},
	// a cluster made, or a node added, is left as it is when asked again
	"cluster_create": {Idempotent: true, Risk: "Leaving a cluster needs a reinstall."},
	"cluster_join":   {Idempotent: true, Risk: "Leaving a cluster needs a reinstall."},
	// a guest moved is on the node asked, and moving it there again changes nothing
	"guest_migrate": {Idempotent: true, Risk: migrateRisk},
	// a storage added is left as it is when asked again the same way
	"storage_add_pbs":       {Additive: true, Idempotent: true},
	"storage_add":           {Additive: true, Idempotent: true},
	"storage_update":        {Idempotent: true, Risk: "The settings it names are overwritten."},
	"storage_download":      {Additive: true, Idempotent: true},
	"storage_volume_update": {Idempotent: true},
	// a guest, copy, pool, job or template made is left as it is when asked again; settings set again change nothing more, and overwrite what was
	"guest_create":           {Additive: true, Idempotent: true},
	"guest_clone":            {Additive: true, Idempotent: true},
	"template_download":      {Additive: true, Idempotent: true},
	"pool_create":            {Additive: true, Idempotent: true},
	"backup_job_create":      {Additive: true, Idempotent: true},
	"guest_config_set":       {Idempotent: true, Risk: "The settings it names are overwritten."},
	"guest_restore":          {Risk: "With replace, the guest's disks are replaced by the backup's."},
	"guest_disk_resize":      {Idempotent: true, Risk: "A disk grown is never shrunk again."},
	"guest_disk_move":        {Idempotent: true, Risk: "With delete_source, the old copy goes."},
	"guest_bulk":             {Idempotent: true, Risk: "Every guest named is started, shut down, suspended or moved."},
	"pool_set":               {Idempotent: true, Risk: "A guest moved leaves its old pool."},
	"backup_job_update":      {Idempotent: true, Risk: "The settings it names are overwritten."},
	"guest_template_convert": {Idempotent: true, Risk: "A template is never started again."},
	// the cluster's settings, high availability and the network: made again or set again, each is as it was asked
	"cluster_options_set": {Idempotent: true, Risk: "The settings it names are overwritten."},
	"mapping_create":      {Additive: true, Idempotent: true},
	"mapping_update":      {Idempotent: true, Risk: "The map it gives replaces what it has."},
	"cpu_model_create":    {Additive: true, Idempotent: true},
	"cpu_model_update":    {Idempotent: true, Risk: "Guests given it see the change when they next start."},
	"ha_resource_add":     {Additive: true, Idempotent: true},
	"ha_resource_update":  {Idempotent: true, Risk: "A guest set to started or stopped is started or stopped."},
	"ha_rule_create":      {Idempotent: true, Risk: "Guests it names may be moved to follow it."},
	"ha_rule_update":      {Idempotent: true, Risk: "Guests it names may be moved to follow it."},
	"ha_disarm":           {Idempotent: true, Risk: "No guest is restarted or moved when its node fails until ha_arm."},
	"ha_arm":              {Idempotent: true, Risk: "Guests are started, stopped or moved as it is told again."},
	"sdn_zone_create":     {Additive: true, Idempotent: true},
	"sdn_vnet_create":     {Additive: true, Idempotent: true},
	"sdn_subnet_create":   {Additive: true, Idempotent: true},
	"sdn_zone_update":     {Idempotent: true, Risk: "The settings it names are overwritten."},
	"sdn_vnet_update":     {Idempotent: true, Risk: "The settings it names are overwritten."},
	"sdn_subnet_update":   {Idempotent: true, Risk: "The settings it names are overwritten."},
	"sdn_apply":           {Idempotent: true, Risk: "Each node's networks are reloaded, which can cut guests off for a moment."},
	// a part of the network made is left as it is when asked again; one set again changes nothing more, and overwrites what was
	"sdn_controller_create": {Additive: true, Idempotent: true},
	"sdn_ipam_create":       {Additive: true, Idempotent: true},
	"sdn_dns_create":        {Additive: true, Idempotent: true},
	"sdn_fabric_create":     {Additive: true, Idempotent: true},
	"sdn_controller_update": {Idempotent: true, Risk: "The settings it names are overwritten."},
	"sdn_ipam_update":       {Idempotent: true, Risk: "The settings it names are overwritten at once."},
	"sdn_dns_update":        {Idempotent: true, Risk: "The settings it names are overwritten at once."},
	"sdn_fabric_update":     {Idempotent: true, Risk: "The settings it names are overwritten."},
	"sdn_fabric_node_set":   {Idempotent: true, Risk: "The node's settings in the fabric are overwritten."},
	"sdn_prefix_list_set":   {Idempotent: true, Risk: "Its entries become those given."},
	"sdn_route_map_set":     {Idempotent: true, Risk: "The entry becomes the one given."},
	"sdn_ip_set":            {Idempotent: true, Risk: "An address held for another card is moved to this one."},
	"sdn_unlock":            {Idempotent: true, Risk: "A program part way through a change may clash with the next."},

	"user_create":                 {Additive: true, Idempotent: true},
	"user_update":                 {Idempotent: true, Risk: "A user disabled, or past the day it expires, can no longer sign in."},
	"user_password":               {Idempotent: true, Risk: "The old password stops working."},
	"token_create":                {Additive: true, Idempotent: true},
	"token_update":                {Risk: "A new secret stops the old one working."},
	"tfa_add":                     {Additive: true, Risk: "Signing in then asks for a second factor."},
	"group_create":                {Additive: true, Idempotent: true},
	"group_update":                {Idempotent: true, Risk: "Users taken out lose what the group gave them."},
	"role_create":                 {Additive: true, Idempotent: true},
	"role_update":                 {Idempotent: true, Risk: "Whoever holds it gains or loses those privileges at once."},
	"acl_grant":                   {Additive: true, Idempotent: true},
	"realm_create":                {Additive: true, Idempotent: true},
	"realm_update":                {Idempotent: true, Risk: "The settings it names are overwritten."},
	"realm_sync":                  {Idempotent: true, Risk: "Users and groups are added, changed or removed as the server says."},
	"realm_sync_job_create":       {Additive: true, Idempotent: true},
	"realm_sync_job_update":       {Idempotent: true, Risk: "The settings it names are overwritten."},
	"firewall_options_set":        {Idempotent: true, Risk: "A firewall turned on stops what its rules do not let through."},
	"firewall_rule_add":           {Additive: true, Idempotent: true, Risk: "What it matches is let through or stopped at once."},
	"firewall_rule_update":        {Idempotent: true, Risk: "What it matches changes at once."},
	"firewall_alias_set":          {Idempotent: true, Risk: "Rules taking it match the new address at once."},
	"firewall_ipset_set":          {Idempotent: true, Risk: "Rules taking it match the new addresses at once."},
	"firewall_group_create":       {Additive: true, Idempotent: true},
	"guest_import":                {Additive: true, Idempotent: true},
	"node_subscription_set":       {Idempotent: true, Risk: "The key it had is replaced, and Proxmox is sent the new one."},
	"replication_create":          {Additive: true, Idempotent: true},
	"replication_update":          {Idempotent: true, Risk: "The settings it names are overwritten."},
	"replication_run":             {Idempotent: true},
	"metric_server_create":        {Additive: true, Idempotent: true},
	"metric_server_update":        {Idempotent: true, Risk: "The settings it names are overwritten."},
	"notification_target_create":  {Additive: true, Idempotent: true},
	"notification_target_update":  {Idempotent: true, Risk: "The settings it names are overwritten."},
	"notification_target_test":    {Risk: "A real notification is sent."},
	"notification_matcher_create": {Additive: true, Idempotent: true},
	"notification_matcher_update": {Idempotent: true, Risk: "The settings it names are overwritten."},
	"node_network_set":            {Idempotent: true, Risk: "It waits until the node's network changes are applied."},
	"node_network_apply":          {Risk: "A wrong change can cut the node off."},
	"node_settings_set":           {Idempotent: true},
	"node_service_control":        {Risk: "What the service does on the node stops while it is down."},
	"node_power":                  {Risk: "The node goes down, and the guests on it with it."},
	"node_maintenance":            {Idempotent: true, Risk: "High availability moves its guests off the node."},
	"node_updates_refresh":        {Idempotent: true},
	"node_repository_set":         {Idempotent: true, Risk: "The node takes its updates from where it is told."},
	"node_certificate_upload":     {Risk: "The node's fingerprint changes, and clients that check it need the new one."},
	"node_disk_storage_create":    {Risk: "The disks given are formatted for it."},
	"node_disk_initgpt":           {Risk: "The disk gets a new, empty partition table."},

	// delete tools carry only what the person is told of them
	"storage_remove":         {Risk: "Its backups stay, and it can be added again."},
	"storage_volume_delete":  {Risk: "The file goes for good."},
	"backup_prune":           {Risk: "The backups it prunes go for good."},
	"mapping_delete":         {Risk: "Guests can no longer be given it."},
	"cpu_model_delete":       {Risk: "It can be made again."},
	"realm_sync_job_delete":  {Risk: "The users it brought in stay."},
	"guest_snapshot_delete":  {Risk: "It cannot be undone."},
	"cluster_node_remove":    {Risk: "The node comes back only by a reinstall."},
	"guest_delete":           {Risk: "Its disks and snapshots go for good."},
	"pool_delete":            {Risk: "Who may use it goes with it."},
	"backup_job_delete":      {Risk: "Its guests are no longer backed up by it."},
	"ha_resource_remove":     {Risk: "The guest is no longer restarted or moved when its node fails."},
	"ha_rule_delete":         {Risk: "The guests it named may run on any node."},
	"sdn_zone_delete":        {Risk: "Its network goes from the nodes once applied."},
	"sdn_vnet_delete":        {Risk: "A guest's card on it loses that network once applied."},
	"sdn_subnet_delete":      {Risk: "What it handed out is forgotten once applied."},
	"sdn_controller_delete":  {Risk: "What it routed stops once applied."},
	"sdn_ipam_delete":        {Risk: "The addresses it kept are forgotten."},
	"sdn_dns_delete":         {Risk: "Guests' names are no longer registered there."},
	"sdn_fabric_delete":      {Risk: "Its nodes stop routing it once applied."},
	"sdn_fabric_node_delete": {Risk: "The node stops routing the fabric once applied."},
	"sdn_prefix_list_delete": {Risk: "What it let through or stopped is no longer, once applied."},
	"sdn_route_map_delete":   {Risk: "Routes are no longer filtered by it once applied."},
	"sdn_ip_delete":          {Risk: "DHCP may hand the address to another card."},
	"sdn_rollback":           {Risk: "Every change waiting for sdn_apply is lost."},

	"user_delete":                 {Risk: "It can sign in again only once added anew."},
	"token_delete":                {Risk: "A program using it can no longer sign in."},
	"tfa_delete":                  {Risk: "Signing in may then need the password alone."},
	"group_delete":                {Risk: "Its members lose what it gave them."},
	"role_delete":                 {Risk: "Whoever held it loses what it gave."},
	"acl_revoke":                  {Risk: "They lose what the roles let them do there."},
	"realm_delete":                {Risk: "Its users can no longer sign in."},
	"firewall_rule_delete":        {Risk: "What it let through or stopped is no longer."},
	"firewall_alias_delete":       {Risk: "Its name for the address goes."},
	"firewall_ipset_delete":       {Risk: "Its entries go with it."},
	"firewall_group_delete":       {Risk: "Its name goes."},
	"node_subscription_delete":    {Risk: "The enterprise repository is closed to the node."},
	"replication_delete":          {Risk: "The copy on the other node goes unless kept."},
	"metric_server_delete":        {Risk: "The cluster's numbers stop going there."},
	"notification_target_delete":  {Risk: "Notifications stop going there."},
	"notification_matcher_delete": {Risk: "What it matched is no longer sent on through it."},
	"node_network_delete":         {Risk: "It goes from the node once its changes are applied."},
	"node_certificate_remove":     {Risk: "The node's fingerprint changes back to its own certificate's."},
	"node_disk_storage_delete":    {Risk: "All it holds goes for good."},
	"node_disk_wipe":              {Risk: "What is on the disk goes for good."},
}

// queued is every tool queued so far, in go-kt's registry, which is made when the first tool is.
func (r *registry) queued() *mcpregistry.Registry {
	if r.tools == nil {
		r.tools = mcpregistry.New(r.config())
	}

	return r.tools
}

// config is what go-kt's registry is told of pve-mcp's tools.
func (r *registry) config() mcpregistry.Config {
	return mcpregistry.Config{
		Toolsets:       Toolsets,
		Essential:      EssentialTools,
		Hints:          toolHints,
		LogError:       r.errorLog,
		CleanAnswers:   answerLength,
		LeaveAsIs:      handles,
		BlankAddresses: serverSaid,
		// a tool's schemas are built when it is first called, as most of what an idle server holds is them; the server is made with
		// server.FixedTools, and the tests build every one
		SchemasOnFirstCall: true,
		// every tool that takes these honours them: a dry run, or a removal without confirm, only says what would be done, so it is not put
		// to the person at the client (--ask)
		DryRun:  "dry_run",
		Confirm: "confirm",
		// named like credentials, these hold none: a token's id and a path. pbsAsked refuses a secret put in either before anyone is asked
		ShownArguments: map[string][]string{"storage_add_pbs": {"token", "secret_file"}},
		// what moving a guest costs depends on how it is moved, so its question says which; a backup server that would not work is refused first
		BeforeAsk: map[string]func(context.Context, mcpregistry.AskedCall) (mcpregistry.AskedCall, error){"guest_migrate": migrateAsked, "storage_add_pbs": pbsAsked},
	}
}

// add queues a typed tool. go-kt's registry sets its annotations from its kind and hints, turns a panic into an error, and sends an empty list as []
// rather than null, which a client would read as "not fetched".
func add[In, Out any](r *registry, kind mcpregistry.Kind, t *mcp.Tool, h mcp.ToolHandlerFor[In, Out]) {
	mcpregistry.Add(r.queued(), kind, t, h)
}

// queueTools queues every tool there is; which of them a session gets is decided after.
func queueTools(r *registry) {
	registerServerTools(r)
	registerNodeTools(r)
	registerNodeAdminTools(r)
	registerNodeInfoTools(r)
	registerDiskTools(r)
	registerStorageManageTools(r)
	registerGuestOpsTools(r)
	registerMappingTools(r)
	registerClusterJobTools(r)
	registerGuestTools(r)
	registerGuestChanges(r)
	registerSnapshotTools(r)
	registerCloudinitTools(r)
	registerGuestImport(r)
	registerStorageTools(r)
	registerTaskTools(r)
	registerBackupTools(r)
	registerAudits(r)
	registerClusterTools(r)
	registerMigrateTools(r)
	registerStorageChanges(r)
	registerGuestMaking(r)
	registerTemplateTools(r)
	registerPoolTools(r)
	registerBackupJobChanges(r)
	registerClusterOptions(r)
	registerHATools(r)
	registerSDNTools(r)
	registerReplicationTools(r)
	registerFirewallTools(r)
	registerUserTools(r)
	registerGroupTools(r)
	registerRoleTools(r)
	registerACLTools(r)
	registerRealmTools(r)
	registerMetricTools(r)
	registerNotifyTools(r)
}

// check refuses options that contradict each other, in the words of the flags and of PVE_ENABLE_WRITE: deletes or asking with writes off.
func (o *Options) check() error {
	return o.selection().Check("PVE")
}

// selection is the options in go-kt's registry's terms.
func (o *Options) selection() mcpregistry.Selection {
	return mcpregistry.Selection{
		EnableWrite:  o.EnableWrite,
		EnableDelete: o.EnableDelete,
		Toolsets:     o.Toolsets,
		Allow:        o.Allow,
		Deny:         o.Deny,
		Ask:          o.Ask,
	}
}

// RegisterAll adds every tool the options permit to the MCP server and returns the names registered. A toolset or pattern that names no tool is
// refused, so a typo cannot quietly hide one. The PVE is not called: one that is down is something the tools report, not a reason to have none.
func RegisterAll(server *mcp.Server, c *pve.Client, opts Options) ([]string, error) {
	if err := opts.check(); err != nil {
		return nil, err
	}
	r := &registry{pve: c, opts: opts, root: opts.Root}
	queueTools(r)

	return r.queued().Register(server, opts.selection())
}

// ToolInfo describes a tool the options would register.
type ToolInfo = mcpregistry.Info

// described is every tool queued with no PVE behind it, for the answers that need none: registering a tool never calls the PVE, only calling it does.
func described(opts Options) *mcpregistry.Registry {
	r := &registry{opts: opts}
	queueTools(r)

	return r.queued()
}

// Describe lists the tools the options would register, for `pve-mcp tools`. It needs no PVE, and makes the same choice RegisterAll does.
func Describe(opts Options) ([]ToolInfo, error) {
	if err := opts.check(); err != nil {
		return nil, err
	}

	return described(opts).Describe(opts.selection())
}

// ToolsetNames lists the curated toolsets, for help output.
func ToolsetNames() []string {
	return mcpregistry.New(mcpregistry.Config{Toolsets: Toolsets}).ToolsetNames()
}

// FamilyNames lists the resource prefixes --toolsets takes, for help output.
func FamilyNames() []string {
	return described(Options{}).FamilyNames()
}

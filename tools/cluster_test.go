package tools

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// A made-up cluster the canned PVE answers for: two nodes, one down; three guests, one a template; three storages, one a Proxmox Backup Server; two
// backup jobs; a backup of each running guest; and a day of tasks. Every yes and no is written 1 or 0, as PVE writes them.

// ago is a moment some time before now, in seconds since 1970, as PVE writes one.
func ago(d time.Duration) int64 { return time.Now().Add(-d).Unix() }

const (
	pbsFingerprint = "AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89"
)

// clusterGuests are the made-up cluster's guests as its list of them gives them, for a test that adds to them.
const clusterGuests = `
		{"id":"qemu/100","type":"qemu","vmid":100,"name":"web","node":"pve1","status":"running","template":0,"cpu":0.5,"maxcpu":2,"mem":536870912,"maxmem":1073741824,"maxdisk":10737418240,"uptime":3600,"tags":"prod;frontend"},
		{"id":"lxc/101","type":"lxc","vmid":101,"name":"db","node":"pve1","status":"stopped","template":0,"maxcpu":1,"maxmem":536870912,"pool":"lab","lock":"backup"},
		{"id":"qemu/900","type":"qemu","vmid":900,"name":"base-template","node":"pve1","status":"stopped","template":1},
		{"id":"qemu/102","type":"qemu","vmid":102,"name":"spare","node":"pve2","status":"unknown","template":0}`

// cluster is the canned PVE answering for the made-up cluster.
func cluster(t *testing.T) *pvetest.Server {
	t.Helper()

	p := pvetest.New(t)
	p.Answer("GET /version", `{"version":"9.3.1","release":"9.3","repoid":"0123abcd"}`)
	p.Answer("GET /access/permissions", `{"/":{"Sys.Audit":1,"VM.Audit":1,"Datastore.Audit":1,"VM.PowerMgmt":1}}`)
	p.Answer("GET /cluster/config/totem", `{"cluster_name":"lab","config_version":"3","interface":{"1":{"linknumber":"1"},"0":{"linknumber":"0"}},"ip_version":"ipv4-6","link_mode":"passive","secauth":"on","version":"2"}`)
	p.Answer("GET /cluster/config/qdevice", `{}`)
	p.Answer("GET /cluster/status", `[
		{"type":"cluster","id":"cluster","name":"lab","nodes":2,"quorate":1,"version":4},
		{"type":"node","id":"node/pve1","name":"pve1","nodeid":1,"online":1,"local":1,"ip":"192.0.2.11"},
		{"type":"node","id":"node/pve2","name":"pve2","nodeid":2,"online":0,"local":0,"ip":"192.0.2.12"}]`)
	p.Answer("GET /nodes", `[
		{"node":"pve1","status":"online","cpu":0.125,"maxcpu":8,"mem":4294967296,"maxmem":17179869184,"uptime":86400,"level":"","ssl_fingerprint":"11:22"},
		{"node":"pve2","status":"offline","level":"c"}]`)
	p.Answer("GET /nodes/pve1/status", `{"pveversion":"pve-manager/9.3.1/0123abcd","cpu":0.25,"loadavg":["0.50","0.40","0.30"],"uptime":86400,
		"cpuinfo":{"model":"Made-up CPU","sockets":1,"cores":4,"cpus":8},"current-kernel":{"release":"6.14.8-2-pve","version":"#1 SMP"},
		"boot-info":{"mode":"efi","secureboot":0},"memory":{"total":17179869184,"used":4294967296,"free":8589934592,"available":12884901888},
		"rootfs":{"total":100,"used":95,"avail":5,"free":5}}`)
	p.AnswerWhen("GET /cluster/resources", "type", "vm", "["+clusterGuests+"]")
	p.Answer("GET /nodes/pve1/qemu/100/status/current", `{"status":"running","vmid":100}`)
	p.Answer("GET /nodes/pve1/lxc/101/status/current", `{"status":"stopped","vmid":101}`)
	p.Answer("GET /nodes/pve1/qemu/900/status/current", `{"status":"stopped","vmid":900,"template":1}`)
	p.AnswerWhen("GET /cluster/resources", "type", "storage", `[
		{"id":"storage/pve1/local","type":"storage","storage":"local","node":"pve1","status":"available","disk":50,"maxdisk":100,"plugintype":"dir","content":"iso,vztmpl,backup","shared":0},
		{"id":"storage/pve1/local-lvm","type":"storage","storage":"local-lvm","node":"pve1","status":"available","disk":96,"maxdisk":100,"plugintype":"lvmthin","shared":0},
		{"id":"storage/pve1/pbs1","type":"storage","storage":"pbs1","node":"pve1","status":"available","disk":10,"maxdisk":100,"plugintype":"pbs","shared":1},
		{"id":"storage/pve2/local","type":"storage","storage":"local","node":"pve2","status":"unknown"},
		{"id":"storage/pve2/local-lvm","type":"storage","storage":"local-lvm","node":"pve2","status":"unknown"}]`)
	p.Answer("GET /storage", `[
		{"storage":"local","type":"dir","path":"/var/lib/vz","content":"iso,vztmpl,backup","digest":"d1"},
		{"storage":"local-lvm","type":"lvmthin","content":"images,rootdir","digest":"d1"},
		{"storage":"pbs1","type":"pbs","content":"backup","server":"192.0.2.10","port":8007,"datastore":"store1","namespace":"pve","fingerprint":"`+pbsFingerprint+`","username":"backup@pbs","prune-backups":"keep-daily=7","digest":"d1"},
		{"storage":"old-nfs","type":"nfs","content":"backup","server":"192.0.2.20","disable":1,"digest":"d1"}]`)
	p.Answer("GET /cluster/backup", `[
		{"id":"nightly","type":"vzdump","enabled":1,"schedule":"02:00","next-run":`+strconv.FormatInt(time.Now().Add(6*time.Hour).Unix(), 10)+`,"storage":"pbs1","all":1,"exclude":"900","mode":"snapshot","prune-backups":{"keep-last":"3"}},
		{"id":"lab-weekly","type":"vzdump","enabled":0,"schedule":"sat 03:00","storage":"local","pool":"lab","mode":"stop","compress":"zstd"}]`)
	p.Answer("GET /nodes/pve1/storage/pbs1/content", fmt.Sprintf(`[
		{"volid":"pbs1:backup/vm/100/2026-12-21T02:00:00Z","content":"backup","format":"pbs-vm","size":1073741824,"vmid":100,"ctime":%d,"subtype":"qemu","protected":0,"verification":{"state":"ok","upid":"UPID:pbs:1"}},
		{"volid":"pbs1:backup/vm/100/2026-12-20T02:00:00Z","content":"backup","format":"pbs-vm","size":1073741824,"vmid":100,"ctime":%d,"subtype":"qemu","protected":1,"verification":{"state":"failed"}}]`, ago(2*time.Hour), ago(26*time.Hour)))
	p.AnswerWhen("GET /nodes/pve1/storage/local/content", "content", "backup", fmt.Sprintf(`[
		{"volid":"local:backup/vzdump-lxc-101-2026_12_01-03_00_00.tar.zst","content":"backup","format":"tar.zst","size":2048,"vmid":101,"ctime":%d,"subtype":"lxc","notes":"db, by hand"}]`, ago(21*24*time.Hour)))
	p.Answer("GET /nodes/pve1/storage/local/content", `[
		{"volid":"local:iso/installer.iso","content":"iso","format":"iso","size":1000,"ctime":100},
		{"volid":"local:backup/vzdump-lxc-101-2026_12_01-03_00_00.tar.zst","content":"backup","format":"tar.zst","size":2048,"vmid":101,"ctime":200}]`)

	return p
}

// task is a task as pve1's list gives it, started some time ago and ended with a status, or running when the status is empty.
func task(kind, id string, started time.Duration, status string) string {
	upid := pvetest.UPID("pve1", kind, id, "root@pam", ago(started))
	if status == "" {
		return fmt.Sprintf(`{"upid":%q,"node":"pve1","type":%q,"id":%q,"user":"root@pam","starttime":%d}`, upid, kind, id, ago(started))
	}

	return fmt.Sprintf(`{"upid":%q,"node":"pve1","type":%q,"id":%q,"user":"root@pam","starttime":%d,"endtime":%d,"status":%q}`, upid, kind, id, ago(started), ago(started)+60, status)
}

// withTasks gives the canned PVE a day of tasks on its one node that answers: a backup that failed, one that went well, a start, and one running
// for a day.
func withTasks(p *pvetest.Server) {
	p.Answer("GET /nodes/pve1/tasks", "["+strings.Join([]string{
		task("vzdump", "", 3*time.Hour, "job errors"),
		task("vzdump", "100", 5*time.Hour, "OK"),
		task("qmstart", "100", 6*time.Hour, "WARNINGS: 1"),
		task("imgcopy", "", 20*time.Hour, ""),
	}, ",")+"]")
}

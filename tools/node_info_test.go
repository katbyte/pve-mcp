package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// pve1Repositories are pve1's sources as PVE installs them: the enterprise repositories of PVE and Ceph, on.
const pve1Repositories = `{"digest":"r1","errors":[],"infos":[],"files":[
	{"path":"/etc/apt/sources.list.d/pve-enterprise.sources","file-type":"sources","repositories":[{"Types":["deb"],"URIs":["https://enterprise.proxmox.com/debian/pve"],"Suites":["trixie"],"Components":["pve-enterprise"],"Enabled":1,"FileType":"sources"}]},
	{"path":"/etc/apt/sources.list.d/ceph.sources","file-type":"sources","repositories":[{"Types":["deb"],"URIs":["https://enterprise.proxmox.com/debian/ceph-squid"],"Suites":["trixie"],"Components":["enterprise"],"Enabled":1,"FileType":"sources"}]}],
	"standard-repos":[{"handle":"enterprise","name":"Enterprise","status":1},{"handle":"no-subscription","name":"No-Subscription"},{"handle":"test","name":"Test"},
		{"handle":"ceph-squid-enterprise","name":"Ceph Squid Enterprise","status":1},{"handle":"ceph-squid-no-subscription","name":"Ceph Squid No-Subscription"}]}`

// A node's updates are listed and fetched anew, and its repositories turned from the enterprise ones to those that need no subscription.
func TestANodesUpdatesAndRepositoriesAreManaged(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	upid := pvetest.UPID("pve1", "aptupdate", "", "root@pam!mcp", time.Now().Unix())
	p.Answer("GET /nodes/pve1/apt/update", `[{"Package":"pve-manager","OldVersion":"9.3.1","Version":"9.3.2","Title":"Proxmox VE","Origin":"Proxmox","Priority":"important"},{"Package":"bash","OldVersion":"5.2.37-1","Version":"5.2.37-2","Origin":"Debian"}]`)
	p.Answer("GET /nodes/pve1/apt/versions", `[{"Package":"proxmox-ve","OldVersion":"9.3.0","Version":"9.3.0","CurrentState":"Installed","RunningKernel":"6.14.8-2-pve","ManagerVersion":"9.3.1"},{"Package":"ceph","Version":"19.2.3","CurrentState":"NotInstalled"}]`)
	p.Answer("POST /nodes/pve1/apt/update", `"`+upid+`"`)
	p.Then("POST /nodes/pve1/apt/update", func(pvetest.Request) { ended(p, upid, "aptupdate", "") })
	p.Answer("GET /nodes/pve1/apt/repositories", pve1Repositories)
	p.Answer("POST /nodes/pve1/apt/repositories", `null`)
	p.Answer("PUT /nodes/pve1/apt/repositories", `null`)
	s := session(t, p, everything)

	got := s.Call(t, "node_updates", map[string]any{"node": "pve1"})
	updates := acctest.Rows(t, got["updates"], "updates")
	if len(updates) != 2 || updates[0]["package"] != "bash" || updates[1]["to"] != "9.3.2" || got["running_kernel"] != "6.14.8-2-pve" || !sameObject(acctest.Object(t, got["proxmox"], "proxmox"), map[string]any{"proxmox-ve": "9.3.0"}) {
		t.Fatalf("node_updates = %v", got)
	}
	p.Answer("GET /nodes/pve1/apt/update-changelogs", `[{"source":"pve-manager","packages":[{"package":"pve-manager","old-version":"9.3.1","new-version":"9.3.2","action":"upgrade"}],
		"entries":[{"version":"9.3.2","date":"Mon, 21 Dec 2026 10:00:00 +0100","urgency":"medium","changes":"\n  * ui: made-up fix\n"}]},{"source":"bash","packages":[],"error":"no changelog found"}]`)
	logs := acctest.Rows(t, s.Call(t, "node_updates", map[string]any{"node": "pve1", "changelogs": true})["changelogs"], "changelogs")
	if len(logs) != 2 || logs[0]["error"] != "no changelog found" || acctest.Strs(t, logs[1]["packages"], "packages")[0] != "pve-manager 9.3.1 to 9.3.2" || acctest.Rows(t, logs[1]["entries"], "entries")[0]["changes"] != "* ui: made-up fix" {
		t.Errorf("changelogs = %v", logs)
	}

	if refreshed := s.Call(t, "node_updates_refresh", map[string]any{"node": "pve1", "wait": 5}); acctest.Num(t, refreshed["updates"], "updates") != 2 || !acctest.BoolOf(acctest.Object(t, refreshed["task"], "task")["ok"]) {
		t.Errorf("node_updates_refresh = %v", refreshed)
	}

	listed := s.Call(t, "node_repository_list", map[string]any{"node": "pve1"})
	if repos := acctest.Rows(t, listed["repositories"], "repositories"); len(repos) != 2 || repos[1]["file"] != "/etc/apt/sources.list.d/pve-enterprise.sources" && repos[0]["file"] != "/etc/apt/sources.list.d/pve-enterprise.sources" {
		t.Errorf("node_repository_list = %v", listed)
	}
	if standard := acctest.Rows(t, listed["standard"], "standard"); standard[0]["state"] != "enabled" || standard[1]["state"] != "absent" {
		t.Errorf("the standard repositories = %v", standard)
	}

	changed := s.Call(t, "node_repository_set", map[string]any{"node": "pve1", "enable": []any{"no-subscription"}, "disable": []any{"enterprise", "ceph-squid-enterprise", "test"}})
	if changes := acctest.Strs(t, changed["changes"], "changes"); len(changes) != 3 || !strings.HasPrefix(changes[0], "turned off https://enterprise.proxmox.com/debian/ceph-squid enterprise") || changes[2] != "added the no-subscription repository" {
		t.Errorf("node_repository_set changes = %v", changes)
	}
	toggled := p.Requests("POST /nodes/pve1/apt/repositories")
	if len(toggled) != 2 || toggled[1].Sent("path") != `"/etc/apt/sources.list.d/pve-enterprise.sources"` || toggled[1].Sent("index") != "0" || toggled[1].Sent("enabled") != "0" || toggled[1].Sent("digest") != `"r1"` {
		t.Errorf("turning repositories off sent %v", toggled)
	}
	if p.Last("PUT /nodes/pve1/apt/repositories").Sent("handle") != `"no-subscription"` {
		t.Errorf("adding a repository sent %s", p.Last("PUT /nodes/pve1/apt/repositories").Body)
	}
	if same := s.Call(t, "node_repository_set", map[string]any{"node": "pve1", "disable": []any{"test"}}); !strings.Contains(acctest.Str(same["note"]), "nothing needed doing") {
		t.Errorf("a repository already off = %v", same)
	}
	if msg := s.CallErr(t, "node_repository_set", map[string]any{"node": "pve1", "enable": []any{"nightly"}}); !strings.Contains(msg, "is not a repository Proxmox offers") {
		t.Errorf("a repository there is none of = %q", msg)
	}
}

// sameObject is whether an answer's object holds what is wanted, and nothing else.
func sameObject(got, want map[string]any) bool {
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)

	return bytes.Equal(a, b)
}

// A node's system log and its access log are read for a window and narrowed as asked.
func TestANodesLogsAreRead(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/journal", `["-- cursor: s=1","Dec 25 11:59:00 pve1 pveproxy[1]: worker 1 started","Dec 25 12:00:00 pve1 pveproxy[1]: worker 2 started","-- cursor: s=2"]`)
	p.Answer("GET /nodes/pve1/access-log", `{"complete":1,"gaps":[],"entries":[{"time":`+itoa(ago(time.Minute))+`,"client":"192.0.2.99","auth-id":"alice@pve","method":"GET","uri":"/api2/json/nodes","status":401,"size":10,"http-version":"1.1"}]}`)
	s := session(t, p, Options{})

	// PVE gives nothing for a count of lines beside a time, so the tail is cut here
	got := s.Call(t, "node_journal", map[string]any{"node": "pve1", "unit": "pveproxy.service", "since": "2h", "priority": "err", "tail": 1})
	query := p.Last("GET /nodes/pve1/journal").Query
	if lines := acctest.Strs(t, got["lines"], "lines"); len(lines) != 1 || !strings.Contains(lines[0], "worker 2 started") || query.Get("unit") != "pveproxy.service" || query.Has("lastentries") || query.Get("since") == "" || query.Get("priority") != "3" {
		t.Errorf("node_journal = %v, sent %v", got, query)
	}
	if msg := s.CallErr(t, "node_journal", map[string]any{"node": "pve1", "priority": "loud"}); !strings.Contains(msg, "is not emerg") {
		t.Errorf("a priority there is none of = %q", msg)
	}

	logged := s.Call(t, "node_access_log", map[string]any{"node": "pve1", "user": "alice@pve", "method": "get", "min_status": 400})
	query = p.Last("GET /nodes/pve1/access-log").Query
	if entries := acctest.Rows(t, logged["entries"], "entries"); len(entries) != 1 || entries[0]["user"] != "alice@pve" || acctest.Num(t, entries[0]["status"], "status") != 401 || query.Get("auth-id") != "alice@pve" || query.Get("method") != "GET" || query.Get("min-status") != "400" || query.Get("limit") != "100" {
		t.Errorf("node_access_log = %v, sent %v", logged, query)
	}
}

// A certificate of one's own is given a node with its key from a file, which is never answered, and taken away again.
func TestANodesCertificateIsGivenAndTakenAway(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	later := itoa(time.Now().Add(400 * 24 * time.Hour).Unix())
	own := `{"filename":"pve-root-ca.pem","subject":"/CN=Proxmox Virtual Environment","issuer":"/CN=Proxmox Virtual Environment","notbefore":1,"notafter":` + later + `,"fingerprint":"AA:AA","public-key-type":"rsaEncryption","public-key-bits":4096,"pem":"-----BEGIN CERTIFICATE-----"},
		{"filename":"pve-ssl.pem","subject":"/CN=pve2.example.net","issuer":"/CN=Proxmox Virtual Environment","san":["pve2.example.net","192.0.2.12"],"notbefore":1,"notafter":` + later + `,"fingerprint":"BB:BB"}`
	p.Answer("GET /nodes/pve2/certificates/info", `[`+own+`]`)
	p.Answer("POST /nodes/pve2/certificates/custom", `{"filename":"pveproxy-ssl.pem","fingerprint":"CC:CC"}`)
	p.Then("POST /nodes/pve2/certificates/custom", func(pvetest.Request) {
		p.Answer("GET /nodes/pve2/certificates/info", `[`+own+`,{"filename":"pveproxy-ssl.pem","subject":"/CN=pve2.example.net","issuer":"/CN=Lab CA","notbefore":1,"notafter":`+later+`,"fingerprint":"CC:CC"}]`)
	})
	p.Answer("DELETE /nodes/pve2/certificates/custom", `null`)
	p.Then("DELETE /nodes/pve2/certificates/custom", func(pvetest.Request) { p.Answer("GET /nodes/pve2/certificates/info", `[`+own+`]`) })
	s := session(t, p, everything)

	if rows := acctest.Rows(t, s.Call(t, "node_certificate_list", map[string]any{"node": "pve2"})["certificates"], "certificates"); len(rows) != 2 || rows[1]["fingerprint"] != "BB:BB" || acctest.Num(t, rows[1]["days_left"], "days_left") < 399 || rows[0]["key"] != "rsaEncryption 4096" {
		t.Errorf("node_certificate_list = %v", rows)
	}
	if msg := s.CallErr(t, "node_certificate_remove", map[string]any{"node": "pve2", "confirm": true}); !strings.Contains(msg, "has none given it") {
		t.Errorf("removing what is not there = %q", msg)
	}

	dir := t.TempDir()
	cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	_ = os.WriteFile(cert, []byte("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"), 0o600)
	_ = os.WriteFile(key, []byte("-----BEGIN PRIVATE KEY-----\nc2VjcmV0LWtleQ\n-----END PRIVATE KEY-----\n"), 0o600)
	got := s.Call(t, "node_certificate_upload", map[string]any{"node": "pve2", "certificate_file": cert, "key_file": key})
	sent := sentAs(p.Last("POST /nodes/pve2/certificates/custom"), "certificates", "key", "restart", "force")
	text, _ := json.Marshal(got)
	if !strings.Contains(sent["key"], "c2VjcmV0LWtleQ") || sent["restart"] != "1" || sent["force"] != "0" || strings.Contains(string(text), "c2VjcmV0LWtleQ") || acctest.Object(t, got["certificate"], "certificate")["issuer"] != "/CN=Lab CA" || !strings.Contains(acctest.Str(got["note"]), "CC:CC") {
		t.Errorf("node_certificate_upload = %s, sent %v", text, sent)
	}
	if msg := s.CallErr(t, "node_certificate_upload", map[string]any{"node": "pve2", "certificate_file": cert, "key_file": cert}); !strings.Contains(msg, "does not hold a private key") {
		t.Errorf("a key file holding a certificate = %q", msg)
	}

	// pve2 now serves CC:CC, so another is refused without replace, and the same one is left as it is
	if msg := s.CallErr(t, "node_certificate_upload", map[string]any{"node": "pve2", "certificate_file": cert, "key_file": key}); !strings.Contains(msg, "replace puts this one in its place") {
		t.Errorf("another without replace = %q", msg)
	}
	s.Call(t, "node_certificate_upload", map[string]any{"node": "pve2", "certificate_file": cert, "key_file": key, "replace": true})
	if force := p.Last("POST /nodes/pve2/certificates/custom").Sent("force"); force != "1" {
		t.Errorf("replacing it sent force %s", force)
	}
	p.Answer("GET /nodes/pve2/certificates/info", `[`+own+`,{"filename":"pveproxy-ssl.pem","subject":"/CN=pve2.example.net","issuer":"/CN=Lab CA","notbefore":1,"notafter":`+later+`,"fingerprint":"`+fingerprintOf("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n")+`"}]`)
	if same := s.Call(t, "node_certificate_upload", map[string]any{"node": "pve2", "certificate_file": cert, "key_file": key}); !strings.Contains(acctest.Str(same["note"]), "serves that certificate already") || len(p.Requests("POST /nodes/pve2/certificates/custom")) != 2 {
		t.Errorf("the same one again = %v", same)
	}
	p.Answer("GET /nodes/pve2/certificates/info", `[`+own+`,{"filename":"pveproxy-ssl.pem","subject":"/CN=pve2.example.net","issuer":"/CN=Lab CA","notbefore":1,"notafter":`+later+`,"fingerprint":"CC:CC"}]`)

	gone := s.Call(t, "node_certificate_remove", map[string]any{"node": "pve2", "confirm": true})
	if !acctest.BoolOf(gone["removed"]) || p.Last("DELETE /nodes/pve2/certificates/custom").Query.Get("restart") != "1" || !strings.Contains(acctest.Str(gone["note"]), "BB:BB") {
		t.Errorf("node_certificate_remove = %v", gone)
	}
}

// A node's devices and what its guests can be given are listed, and how busy a node, a guest and a storage have been is summed up.
func TestANodesHardwareAndHistoryAreRead(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/hardware/pci", `[{"id":"0000:00:02.0","class":"0x030000","vendor":"0x8086","vendor_name":"Intel","device":"0x46a6","device_name":"UHD Graphics","iommugroup":1,"mdev":1}]`)
	p.Answer("GET /nodes/pve1/hardware/usb", `[{"busnum":1,"devnum":2,"port":1,"usbpath":"1","vendid":"0x0627","prodid":"0x0001","manufacturer":"QEMU","product":"QEMU USB Tablet","speed":"480","class":0,"level":1}]`)
	p.Answer("GET /nodes/pve1/capabilities/qemu/cpu", `[{"name":"x86-64-v2-AES","vendor":"default","custom":0},{"name":"custom-lab","vendor":"GenuineIntel","custom":1}]`)
	p.Answer("GET /nodes/pve1/capabilities/qemu/machines", `[{"id":"pc-i440fx-9.2","type":"i440fx","version":"9.2"},{"id":"pc-q35-9.2","type":"q35","version":"9.2"}]`)
	points := `[{"time":1000,"cpu":0.1,"memused":100,"memtotal":1000},{"time":1060,"cpu":0.3,"memused":300,"memtotal":1000},{"time":1120}]`
	for _, call := range []string{"GET /nodes/pve1/rrddata", "GET /nodes/pve1/qemu/100/rrddata", "GET /nodes/pve1/storage/local/rrddata"} {
		p.Answer(call, points)
	}
	s := session(t, p, Options{})

	hw := s.Call(t, "node_hardware", map[string]any{"node": "pve1"})
	if pci := acctest.Rows(t, hw["pci"], "pci"); len(pci) != 1 || pci[0]["device"] != "UHD Graphics" || acctest.Num(t, pci[0]["iommu_group"], "iommu_group") != 1 || !acctest.BoolOf(pci[0]["mediated"]) {
		t.Errorf("the PCI devices = %v", hw)
	}
	if usb := acctest.Rows(t, hw["usb"], "usb"); len(usb) != 1 || usb[0]["id"] != "0627:0001" || usb[0]["port"] != "1-1" {
		t.Errorf("the USB devices = %v", hw)
	}
	caps := s.Call(t, "node_capabilities", map[string]any{"node": "pve1"})
	if cpus := acctest.Rows(t, caps["cpu_models"], "cpu_models"); len(cpus) != 2 || cpus[0]["name"] != "custom-lab" || !acctest.BoolOf(cpus[0]["custom"]) || !slices.Equal(acctest.Strs(t, caps["machines"], "machines"), []string{"pc-q35-9.2", "pc-i440fx-9.2"}) {
		t.Errorf("node_capabilities = %v", caps)
	}

	for tool, args := range map[string]map[string]any{"node_history": {"node": "pve1"}, "guest_history": {"guest": "web", "points": true}, "storage_history": {"storage": "local", "timeframe": "day", "most": true}} {
		got := s.Call(t, tool, args)
		cpu := acctest.Object(t, acctest.Object(t, got["summary"], "summary")["cpu"], "cpu")
		average, isNumber := cpu["average"].(float64)
		if cpu["least"] != 0.1 || cpu["most"] != 0.3 || !isNumber || average < 0.199 || average > 0.201 || (args["points"] != nil) != (got["points"] != nil) {
			t.Errorf("%s = %v", tool, got)
		}
	}
	if q := p.Last("GET /nodes/pve1/storage/local/rrddata").Query; q.Get("timeframe") != "day" || q.Get("cf") != "MAX" {
		t.Errorf("storage_history sent %v", q)
	}
	if msg := s.CallErr(t, "node_history", map[string]any{"node": "pve1", "timeframe": "fortnight"}); !strings.Contains(msg, "is not hour, day") {
		t.Errorf("a timeframe there is none of = %q", msg)
	}
}

// A node's updates, repositories, logs, certificates and capabilities are refused what PVE would refuse, and only described on a dry run or without
// confirm.
func TestANodesUpkeepIsRefusedOrOnlyDescribed(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	later := itoa(time.Now().Add(400 * 24 * time.Hour).Unix())
	p.Answer("GET /nodes/pve1/apt/update", `[]`)
	p.Answer("GET /nodes/pve1/apt/repositories", pve1Repositories)
	p.Answer("GET /nodes/pve1/journal", `["Dec 25 12:00:00 pve1 kernel: a line"]`)
	p.Answer("GET /nodes/pve1/certificates/info", `[{"filename":"pveproxy-ssl.pem","subject":"/CN=pve1.example.net","issuer":"/CN=Lab CA","notbefore":1,"notafter":`+later+`,"fingerprint":"CC:CC"}]`)
	p.Answer("GET /nodes/pve1/capabilities/qemu/cpu", `[{"name":"cortex-a72","vendor":"ARM","custom":0}]`)
	p.Answer("GET /nodes/pve1/capabilities/qemu/machines", `[{"id":"virt-9.2","type":"virt","version":"9.2"}]`)
	s := session(t, p, everything)

	dir := t.TempDir()
	cert, key, notPEM := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"), filepath.Join(dir, "plain.txt")
	_ = os.WriteFile(cert, []byte("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"), 0o600)
	_ = os.WriteFile(key, []byte("-----BEGIN PRIVATE KEY-----\nc2VjcmV0LWtleQ\n-----END PRIVATE KEY-----\n"), 0o600)
	_ = os.WriteFile(notPEM, []byte("not a certificate\n"), 0o600)

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"node_journal", map[string]any{"node": "pve1", "since": "yesterday"}, `since "yesterday" is not a time ago, as 30m or 2h`},
		{"node_repository_set", map[string]any{"node": "pve1"}, "give repositories to enable or disable, by handle"},
		{"node_repository_set", map[string]any{"node": "pve1", "enable": []any{"test"}, "disable": []any{"test"}}, "test is both enabled and disabled: do one"},
		{"node_certificate_upload", map[string]any{"node": "pve1", "certificate_file": dir, "key_file": key}, dir + " is not a file holding a certificate"},
		{"node_certificate_upload", map[string]any{"node": "pve1", "certificate_file": notPEM, "key_file": key}, notPEM + " does not hold a certificate in PEM, which starts -----BEGIN"},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}

	s.Call(t, "node_journal", map[string]any{"node": "pve1", "kernel": true})
	if p.Last("GET /nodes/pve1/journal").Query.Get("kernel") != "1" {
		t.Errorf("only the kernel's lines asked %v", p.Last("GET /nodes/pve1/journal").Query)
	}
	if caps := s.Call(t, "node_capabilities", map[string]any{"node": "pve1", "arch": "aarch64"}); p.Last("GET /nodes/pve1/capabilities/qemu/cpu").Query.Get("arch") != "aarch64" || len(acctest.Rows(t, caps["cpu_models"], "cpu_models")) != 1 {
		t.Errorf("an ARM node's capabilities = %v, asked %v", caps, p.Last("GET /nodes/pve1/capabilities/qemu/cpu").Query)
	}
	if got := s.Call(t, "node_certificate_remove", map[string]any{"node": "pve1"}); acctest.Str(got["note"]) != "nothing was removed: confirm removes it" {
		t.Errorf("without confirm = %v", got)
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		said string
	}{
		{"node_updates_refresh", map[string]any{"node": "pve1", "dry_run": true}, "pve1"},
		{"node_repository_set", map[string]any{"node": "pve1", "enable": []any{"no-subscription"}, "disable": []any{"enterprise"}, "dry_run": true}, "no-subscription"},
		{"node_certificate_upload", map[string]any{"node": "pve1", "certificate_file": cert, "key_file": key, "replace": true, "dry_run": true}, "pve1"},
	} {
		got := s.Call(t, c.tool, c.args)
		if said := strings.Join(acctest.Strs(t, got["changes"], "changes"), " "); !strings.Contains(said, c.said) {
			t.Errorf("%s's dry run = %v, want %q in what it says", c.tool, got, c.said)
		}
	}
	if slices.ContainsFunc(p.Calls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
		t.Errorf("something was changed: %v", p.Calls())
	}
}

// A node's past runs of apt are listed newest first, and one asked for by when it began is shown with its log and changelogs.
func TestANodesUpdateHistoryIsRead(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/apt/history", `[{"start-time":1766300000,"end-time":1766300060,"start-index":0,"command-line":"apt-get install htop","requested-by":"root","running":0,"packages":[{"package":"htop","action":"install","new-version":"3.4.1-5"}]},
		{"start-time":1766400000,"end-time":1766400300,"start-index":3,"command-line":"apt-get dist-upgrade","requested-by":"root","running":0,"error":"Sub-process /usr/bin/dpkg returned an error code (1)","packages":[{"package":"bash","action":"upgrade","old-version":"5.2.37-1","new-version":"5.2.37-2"}]}]`)
	p.Answer("GET /nodes/pve1/apt/termlog", `"Setting up bash (5.2.37-2) ...\n"`)
	p.Answer("GET /nodes/pve1/apt/transaction-changelogs", `[{"source":"bash","packages":[{"package":"bash","old-version":"5.2.37-1","new-version":"5.2.37-2"}],"entries":[{"version":"5.2.37-2","changes":"  * made-up fix"}]}]`)
	s := session(t, p, writes)

	got := s.Call(t, "node_update_history", map[string]any{"node": "pve1"})
	runs := acctest.Rows(t, got["runs"], "runs")
	if len(runs) != 2 || runs[0]["command"] != "apt-get dist-upgrade" || acctest.Strs(t, runs[0]["packages"], "packages")[0] != "bash 5.2.37-1 to 5.2.37-2" || acctest.Strs(t, runs[1]["packages"], "packages")[0] != "htop 3.4.1-5 (install)" || got["log"] != nil {
		t.Fatalf("node_update_history = %v", got)
	}

	shown := s.Call(t, "node_update_history", map[string]any{"node": "pve1", "run": runs[0]["started"]})
	if asked := p.Last("GET /nodes/pve1/apt/termlog").Query; asked.Get("start-time") != "1766400000" || asked.Get("start-index") != "3" || !strings.Contains(acctest.Str(shown["log"]), "Setting up bash") || len(acctest.Rows(t, shown["changelogs"], "changelogs")) != 1 {
		t.Errorf("one run = %v, asked %v", shown, asked)
	}
	if msg := s.CallErr(t, "node_update_history", map[string]any{"node": "pve1", "run": "2001-01-01T00:00:00Z"}); !strings.Contains(msg, "no run begun at") {
		t.Errorf("a run not there = %q", msg)
	}
}

// A subscription key is given from a file and never shown, left alone when the node has it, and taken away only on confirm.
func TestANodesSubscriptionKeyIsSetAndTakenAway(t *testing.T) {
	t.Parallel()

	p := cluster(t)
	p.Answer("GET /nodes/pve1/subscription", `{"status":"notfound","message":"There is no subscription key","serverid":"0123ABCD"}`)
	p.Answer("PUT /nodes/pve1/subscription", `null`)
	p.Then("PUT /nodes/pve1/subscription", func(pvetest.Request) {
		p.Answer("GET /nodes/pve1/subscription", `{"status":"invalid","message":"Invalid subscription key","key":"pve1c-0123456789","productname":"Made-up Product","checktime":1766900000}`)
	})
	p.Answer("DELETE /nodes/pve1/subscription", `null`)
	s := session(t, p, everything)
	key := secretIn(t, "pve1c-0123456789")

	if dry := s.Call(t, "node_subscription_set", map[string]any{"node": "pve1", "key_file": key, "dry_run": true}); len(acctest.Strs(t, dry["changes"], "changes")) != 1 || len(p.Requests("PUT /nodes/pve1/subscription")) != 0 {
		t.Errorf("a dry run = %v", dry)
	}
	if msg := s.CallErr(t, "node_subscription_delete", map[string]any{"node": "pve9"}); !strings.Contains(msg, "pve9") {
		t.Errorf("a node not there = %q", msg)
	}
	if none := s.Call(t, "node_subscription_delete", map[string]any{"node": "pve1", "confirm": true}); !strings.Contains(acctest.Str(none["note"]), "has no subscription key") || len(p.Requests("DELETE /nodes/pve1/subscription")) != 0 {
		t.Errorf("no key to take away = %v", none)
	}

	set := s.Call(t, "node_subscription_set", map[string]any{"node": "pve1", "key_file": key})
	if sent := p.Last("PUT /nodes/pve1/subscription").Sent("key"); sent != `"pve1c-0123456789"` || strings.Contains(fmt.Sprint(set), "0123456789") || !strings.Contains(acctest.Str(set["note"]), "Invalid subscription key") {
		t.Errorf("node_subscription_set sent %s, answered %v", sent, set)
	}
	if again := s.Call(t, "node_subscription_set", map[string]any{"node": "pve1", "key_file": key}); !strings.Contains(acctest.Str(again["note"]), "has that key already") || len(p.Requests("PUT /nodes/pve1/subscription")) != 1 {
		t.Errorf("the same key again = %v", again)
	}

	if dry := s.Call(t, "node_subscription_delete", map[string]any{"node": "pve1"}); !strings.Contains(acctest.Strs(t, dry["would_go"], "would_go")[0], "Made-up Product") {
		t.Errorf("a delete without confirm = %v", dry)
	}
	s.Call(t, "node_subscription_delete", map[string]any{"node": "pve1", "confirm": true})
	if len(p.Requests("DELETE /nodes/pve1/subscription")) != 1 {
		t.Error("node_subscription_delete removed nothing")
	}
}

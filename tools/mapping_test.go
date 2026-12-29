package tools

import (
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/sdk/pvetest"
)

// mappingCluster is the canned cluster with a folder mapped on pve1 that web is given, a PCI device that a node check finds wrong, and a CPU model
// web runs as.
func mappingCluster(t *testing.T) *pvetest.Server {
	t.Helper()

	p := cluster(t)
	p.Answer("GET /cluster/mapping/dir", `[{"id":"share","description":"the lab's files","map":["node=pve1,path=/srv/share"]}]`)
	p.Answer("GET /cluster/mapping/dir/share", `{"id":"share","description":"the lab's files","map":["node=pve1,path=/srv/share"],"digest":"m1"}`)
	p.Answer("GET /cluster/mapping/pci", `[]`)
	p.AnswerWhen("GET /cluster/mapping/pci", "check-node", "pve1", `[]`)
	p.Answer("GET /cluster/mapping/usb", `[{"id":"key","map":["node=pve1,id=0781:5583"],"error":"device not found"}]`)
	p.Answer("GET /cluster/mapping/usb/key", `{"id":"key","map":["node=pve1,id=0781:5583"],"digest":"u1"}`)
	p.Answer("GET /cluster/qemu/custom-cpu-models", `[{"cputype":"custom-lab","reported-model":"x86-64-v2-AES","flags":"+aes;-pcid","hidden":0,"digest":"q1"}]`)
	p.Answer("GET /nodes/pve1/qemu/100/config", `{"name":"web","cpu":"custom-lab","virtiofs0":"share,cache=always","digest":"c1"}`)
	p.Answer("GET /nodes/pve1/qemu/900/config", `{"name":"base-template","template":1,"digest":"c9"}`)

	return p
}

// Mappings are listed with what is wrong with them, made, changed and removed; one a guest is given is never removed.
func TestDevicesAndFoldersAreMapped(t *testing.T) {
	t.Parallel()

	p := mappingCluster(t)
	p.Answer("POST /cluster/mapping/dir", `null`)
	p.Then("POST /cluster/mapping/dir", func(pvetest.Request) {
		p.Answer("GET /cluster/mapping/dir", `[{"id":"share","map":["node=pve1,path=/srv/share"]},{"id":"iso","map":["node=pve1,path=/srv/iso","node=pve2,path=/srv/iso"]}]`)
		p.Answer("GET /cluster/mapping/dir/iso", `{"id":"iso","map":["node=pve1,path=/srv/iso","node=pve2,path=/srv/iso"],"digest":"m2"}`)
	})
	p.Answer("PUT /cluster/mapping/usb/key", `null`)
	p.Answer("PUT /cluster/mapping/dir/share", `null`)
	p.Answer("DELETE /cluster/mapping/usb/key", `null`)
	s := session(t, p, everything)

	rows := acctest.Rows(t, s.Call(t, "mapping_list", nil)["mappings"], "mappings")
	if len(rows) != 2 || rows[0]["kind"] != "dir" || !slices.Equal(acctest.Strs(t, rows[1]["problems"], "problems"), []string{"device not found"}) {
		t.Errorf("mapping_list = %v", rows)
	}

	made := s.Call(t, "mapping_create", map[string]any{"kind": "dir", "id": "iso", "map": []any{"node=pve1,path=/srv/iso", "node=pve2,path=/srv/iso"}})
	if sent := p.Last("POST /cluster/mapping/dir").Sent("map"); sent != `["node=pve1,path=/srv/iso","node=pve2,path=/srv/iso"]` || acctest.Object(t, made["mapping"], "mapping")["id"] != "iso" {
		t.Errorf("mapping_create sent %s and answered %v", sent, made)
	}
	if again := s.Call(t, "mapping_create", map[string]any{"kind": "dir", "id": "iso", "map": []any{"node=pve2,path=/srv/iso", "node=pve1,path=/srv/iso"}}); !strings.Contains(acctest.Str(again["note"]), "nothing needed doing") {
		t.Errorf("the same again = %v", again)
	}
	for _, c := range []struct {
		args map[string]any
		says string
	}{
		{map[string]any{"kind": "dir", "id": "share", "map": []any{"node=pve1,path=/srv/other"}}, "mapped otherwise: mapping_update changes it"},
		{map[string]any{"kind": "dir", "id": "new", "map": []any{"path=/srv/other"}}, "names no node"},
		{map[string]any{"kind": "disk", "id": "new", "map": []any{"node=pve1,path=/srv/other"}}, "is not pci, usb or dir"},
	} {
		if msg := s.CallErr(t, "mapping_create", c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%v = %q, want %q", c.args, msg, c.says)
		}
	}

	// a mapping is changed with its map sent whether it changes or not, as PVE takes it only so
	s.Call(t, "mapping_update", map[string]any{"kind": "dir", "id": "share", "description": "the lab's share"})
	if sent := sentAs(p.Last("PUT /cluster/mapping/dir/share"), "map", "digest"); sent["map"] != `["node=pve1,path=/srv/share"]` || sent["digest"] != `"m1"` {
		t.Errorf("changing a folder's description sent %v", sent)
	}
	if got := s.Call(t, "mapping_update", map[string]any{"kind": "usb", "id": "key", "description": "the lab's key"}); !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{`set its description to "the lab's key"`}) {
		t.Errorf("mapping_update = %v", got)
	}
	if sent := sentAs(p.Last("PUT /cluster/mapping/usb/key"), "map", "description", "digest"); sent["map"] != `["node=pve1,id=0781:5583"]` || sent["digest"] != `"u1"` {
		t.Errorf("changing it sent %v", sent)
	}

	if msg := s.CallErr(t, "mapping_delete", map[string]any{"kind": "dir", "id": "share", "confirm": true}); !strings.Contains(msg, "is given to 100 (web)'s virtiofs0") {
		t.Errorf("removing a folder web is given = %q", msg)
	}
	asked := s.Call(t, "mapping_delete", map[string]any{"kind": "usb", "id": "key"})
	if goes := acctest.Strs(t, asked["would_go"], "would_go"); len(goes) != 2 || !strings.Contains(goes[1], "102 (spare)") {
		t.Errorf("without confirm = %v", asked)
	}
	if got := s.Call(t, "mapping_delete", map[string]any{"kind": "usb", "id": "key", "confirm": true}); !acctest.BoolOf(got["removed"]) {
		t.Errorf("mapping_delete = %v", got)
	}
}

// CPU models are listed, made from a model with flags, changed by what differs, and removed; one a guest runs as is never removed.
func TestCPUModelsAreMadeChangedAndRemoved(t *testing.T) {
	t.Parallel()

	p := mappingCluster(t)
	p.Answer("POST /cluster/qemu/custom-cpu-models", `null`)
	p.Then("POST /cluster/qemu/custom-cpu-models", func(pvetest.Request) {
		p.Answer("GET /cluster/qemu/custom-cpu-models", `[{"cputype":"custom-lab","reported-model":"x86-64-v2-AES","flags":"+aes;-pcid","digest":"q1"},{"cputype":"custom-old","reported-model":"kvm64","digest":"q1"}]`)
	})
	p.Answer("PUT /cluster/qemu/custom-cpu-models/lab", `null`)
	p.Answer("DELETE /cluster/qemu/custom-cpu-models/old", `null`)
	s := session(t, p, everything)

	models := acctest.Rows(t, s.Call(t, "cpu_model_list", nil)["models"], "models")
	if len(models) != 1 || models[0]["name"] != "lab" || !slices.Equal(acctest.Strs(t, models[0]["flags"], "flags"), []string{"+aes", "-pcid"}) {
		t.Errorf("cpu_model_list = %v", models)
	}
	if got := s.Call(t, "cpu_model_create", map[string]any{"name": "old", "reported_model": "kvm64"}); acctest.Object(t, got["model"], "model")["name"] != "old" || p.Last("POST /cluster/qemu/custom-cpu-models").Sent("cputype") != `"old"` {
		t.Errorf("cpu_model_create = %v", got)
	}
	if msg := s.CallErr(t, "cpu_model_create", map[string]any{"name": "lab", "reported_model": "EPYC"}); !strings.Contains(msg, "set otherwise (reported-model)") {
		t.Errorf("a model there set otherwise = %q", msg)
	}

	got := s.Call(t, "cpu_model_update", map[string]any{"name": "custom-lab", "flags": []any{"+aes"}})
	if !slices.Equal(acctest.Strs(t, got["changes"], "changes"), []string{"set flags from +aes;-pcid to +aes"}) || p.Last("PUT /cluster/qemu/custom-cpu-models/lab").Sent("digest") != `"q1"` {
		t.Errorf("cpu_model_update = %v", got)
	}

	if msg := s.CallErr(t, "cpu_model_delete", map[string]any{"name": "lab", "confirm": true}); !strings.Contains(msg, "is given to 100 (web)'s cpu") {
		t.Errorf("removing the model web runs as = %q", msg)
	}
	if out := s.Call(t, "cpu_model_delete", map[string]any{"name": "old", "confirm": true}); !acctest.BoolOf(out["removed"]) {
		t.Errorf("cpu_model_delete = %v", out)
	}
}

// Mappings and CPU models are refused what PVE would refuse, checked on a node when asked, left alone when already as asked, and only described on a
// dry run or without confirm.
func TestMappingsAndCPUModelsAreRefusedLeftAloneOrOnlyDescribed(t *testing.T) {
	t.Parallel()

	p := mappingCluster(t)
	p.AnswerWhen("GET /cluster/mapping/pci", "check-node", "pve1", `[{"id":"gpu","map":["node=pve1,path=0000:01:00.0"],"checks":[{"severity":"warning","message":"device is in use"}]}]`)
	p.Answer("GET /cluster/qemu/custom-cpu-models", `[{"cputype":"custom-lab","reported-model":"x86-64-v2-AES","flags":"+aes;-pcid","digest":"q1"},{"cputype":"custom-old","reported-model":"kvm64","digest":"q1"}]`)
	s := session(t, p, everything)

	checked := acctest.Rows(t, s.Call(t, "mapping_list", map[string]any{"kind": "pci", "check": "pve1"})["mappings"], "mappings")
	if len(checked) != 1 || !slices.Equal(acctest.Strs(t, checked[0]["problems"], "problems"), []string{"warning: device is in use"}) {
		t.Errorf("the PCI mappings checked on pve1 = %v", checked)
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"mapping_list", map[string]any{"kind": "disk"}, `kind "disk" is not pci, usb or dir`},
		{"mapping_create", map[string]any{"kind": "dir", "id": "bad id!", "map": []any{"node=pve1,path=/srv/x"}}, "is not a name PVE takes for a mapping"},
		{"mapping_create", map[string]any{"kind": "dir", "id": "empty", "map": []any{}}, "map is required"},
		{"mapping_update", map[string]any{"kind": "dir", "id": "share"}, "give map or description"},
		{"mapping_update", map[string]any{"kind": "dir", "id": "nope", "description": "x"}, "there is no dir mapping nope"},
		{"mapping_update", map[string]any{"kind": "dir", "id": "share", "map": []any{"path=/srv/x"}}, "names no node"},
		{"mapping_delete", map[string]any{"kind": "dir", "id": "nope"}, "there is no dir mapping nope"},
		{"cpu_model_create", map[string]any{"name": "1bad", "reported_model": "kvm64"}, "is not a name PVE takes for a CPU model"},
		{"cpu_model_update", map[string]any{"name": "nope", "flags": []any{"+aes"}}, "there is no CPU model nope"},
		{"cpu_model_delete", map[string]any{"name": "nope"}, "there is no CPU model nope"},
	} {
		if msg := s.CallErr(t, c.tool, c.args); !strings.Contains(msg, c.says) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, msg, c.says)
		}
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"mapping_update", map[string]any{"kind": "dir", "id": "share", "map": []any{"node=pve1,path=/srv/share"}, "description": "the lab's files"}, "nothing needed doing: the dir mapping share is already as asked"},
		{"cpu_model_create", map[string]any{"name": "lab", "reported_model": "x86-64-v2-AES", "flags": []any{"+aes", "-pcid"}}, "nothing needed doing: the CPU model lab is already so"},
		{"cpu_model_delete", map[string]any{"name": "old"}, "nothing was removed: confirm removes it"},
	} {
		if got := s.Call(t, c.tool, c.args); !strings.Contains(acctest.Str(got["note"]), c.says) {
			t.Errorf("%s %v = %v, want %q", c.tool, c.args, got, c.says)
		}
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		said string
	}{
		{"mapping_create", map[string]any{"kind": "pci", "id": "gpu2", "map": []any{"node=pve1,path=0000:02:00.0"}, "description": "a spare", "mdev": true, "live_migration": true, "dry_run": true}, "gpu2"},
		{"mapping_update", map[string]any{"kind": "dir", "id": "share", "map": []any{"node=pve1,path=/srv/other"}, "description": "", "dry_run": true}, "would take away its description"},
		{"cpu_model_create", map[string]any{"name": "fast", "reported_model": "EPYC", "flags": []any{"+aes"}, "dry_run": true}, "fast"},
		{"cpu_model_update", map[string]any{"name": "old", "reported_model": "qemu64", "dry_run": true}, "set reported-model from kvm64 to qemu64"},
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

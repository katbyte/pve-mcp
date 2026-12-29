//go:build acceptance

package pve_test

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pandorest/config"
	"github.com/katbyte/pandorest/definitions"
	"github.com/katbyte/pandorest/sweep"
	"github.com/katbyte/pve-mcp/acceptance/layout"
	"github.com/katbyte/pve-mcp/sdk/pandorest/workarounds"
)

// Every read PVE has is called once, and the shape of what it answered, never a value, is kept in api-defs/pve-answers-<version>.json: the import
// gives each record the fields it was seen to send that the description leaves out (LearnFields). It runs last, against the guests, storage and
// cluster the tests before it leave, with both guests running: a number only ever seen as 0 is learned as a fraction, and a stopped guest's are 0.
// What a read answers fails nothing here, as the reads the tools use are held to their records before it.
//
//nolint:paralleltest // see reads_test.go
func TestEveryReadsAnswerIsNoted(t *testing.T) {
	containerRunning(t)

	svc, _ := config.Find(workarounds.Services, workarounds.Service)
	svc, err := svc.In(filepath.Join("..", "..")).Resolve()
	if err != nil {
		t.Fatal(err)
	}
	defs, err := definitions.Load(svc.Path(svc.Definitions))
	if err != nil {
		t.Fatal(err)
	}

	fixtures := sweep.Fixtures{Path: map[string]string{
		"node": layout.Node, "qemu/vmid": strconv.Itoa(layout.WebVM), "lxc/vmid": strconv.Itoa(layout.DB), "storage": layout.BackupStorage,
		"backup/id": layout.Nightly, "poolid": layout.Pool, "userid": layout.Root, "tokenid": layout.Token, "realm": "pam", "roleid": "PVEAuditor",
		"iface": "vmbr0", "service": "pveproxy",
	}}
	if tasks, err := live.c.GetNodesByNodeTasks(t.Context(), layout.Node); err == nil && len(tasks.Answer) > 0 {
		fixtures.Path["upid"] = tasks.Answer[0].Upid
	}
	if held, err := live.c.GetNodesByNodeStorageByStorageContent(t.Context(), layout.Node, layout.BackupStorage); err == nil && len(held.Answer) > 0 {
		fixtures.Path["volume"] = held.Answer[0].Volid
	}

	notes := svc.AnswerNotes()
	survey, err := sweep.Sweep{Definitions: defs, Client: live.c, StatusCode: client.StatusCode, Fixtures: fixtures, Notes: notes, Timeout: 20 * time.Second}.Survey(t.Context(), map[string]string{
		"GetNodesByNodeVncwebsocket": "a connection for a console, which waits to be spoken to",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Log(survey)

	if err := notes.Save(svc.Path(svc.AnswersPath(svc.Version))); err != nil {
		t.Fatal(err)
	}
}

//go:build acceptance

package pve_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/httpc"
	"github.com/katbyte/go-kt/pointer"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pbs-mcp/sdk/pbs"
	"github.com/katbyte/pve-mcp/acceptance/layout"
	"github.com/katbyte/pve-mcp/acceptance/setup"
	"github.com/katbyte/pve-mcp/sdk/pve"
)

// pbsUser is who the nodes back up as on the backup server, signing in only by its tokens.
const pbsUser = "pve@pbs"

// The backup server beside the nodes is added as a storage with the two SDKs, as an operator's own code would: pbs-mcp's makes a token that may only
// back up into the namespace, and this one adds the server with it, backs db up to it, and reads the backup and its task back, each into its record
// whole. The storage and the token are removed at the end, which leaves the backup on the server.
//
//nolint:paralleltest // the tests share one PVE
func TestABackupServerIsAddedAndBackedUpTo(t *testing.T) {
	ctx := t.Context()
	id, secret := backupToken(t, "sdk-"+strconv.FormatInt(time.Now().Unix(), 36))

	port, err := strconv.ParseInt(live.pbs.port, 10, 64)
	if err != nil {
		t.Fatalf("PVE_TEST_PBS_PORT is %q: %v", live.pbs.port, err)
	}
	if _, err := live.c.PostStorage(ctx, pve.PostStorageRequest{Storage: layout.PBSStorage, Type: "pbs", Server: live.pbs.server, Port: port, Datastore: layout.PBSDatastore, Namespace: layout.PBSNamespace, Fingerprint: live.pbs.fingerprint, Username: id, Password: secret, Content: "backup"}); err != nil {
		t.Fatalf("adding the backup server as %s: %v", layout.PBSStorage, err)
	}
	t.Cleanup(func() {
		if _, err := live.c.DeleteStorageByStorage(context.WithoutCancel(ctx), layout.PBSStorage); err != nil {
			t.Errorf("removing the storage %s: %v", layout.PBSStorage, err)
		}
	})
	fits(t, "/storage/"+layout.PBSStorage, pve.GetStorageByStorageAnswer{})
	fits(t, "/nodes/"+layout.Node+"/storage/"+layout.PBSStorage+"/status", pve.GetNodesByNodeStorageByStorageStatusAnswer{})

	const notes = "to the backup server, by the SDK's live tests"
	ran, err := live.c.PostNodesByNodeVzdump(ctx, layout.Node, pve.PostNodesByNodeVzdumpRequest{Vmid: strconv.Itoa(layout.DB), Storage: layout.PBSStorage, Mode: "stop", NotesTemplate: notes})
	if err != nil {
		t.Fatalf("backing up %d to %s: %v", layout.DB, layout.PBSStorage, err)
	}
	if err := (&setup.PVE{Root: live.c, Node: layout.Node, Logf: t.Logf}).Wait(ctx, ran.Answer); err != nil {
		t.Fatalf("backing up %d to %s: %v", layout.DB, layout.PBSStorage, err)
	}
	upid := pointer.From(ran.Answer)

	res, err := live.c.GetNodesByNodeTasksByUpidStatus(ctx, layout.Node, upid)
	if err != nil {
		t.Fatal(err)
	}
	task, err := res.Record()
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "stopped" || task.Exitstatus != "OK" || task.Type != "vzdump" || task.Id != strconv.Itoa(layout.DB) {
		t.Errorf("the backup's task = %+v", task)
	}
	fits(t, "/nodes/"+layout.Node+"/tasks/"+upid+"/status", pve.GetNodesByNodeTasksByUpidStatusAnswer{})

	content, err := live.c.GetNodesByNodeStorageByStorageContent(ctx, layout.Node, layout.PBSStorage, pve.GetNodesByNodeStorageByStorageContentOptions{Content: "backup", Vmid: new(int64(layout.DB))})
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Answer) != 1 || content.Answer[0].Format != "pbs-ct" || !strings.HasPrefix(content.Answer[0].Volid, layout.PBSStorage+":backup/ct/"+strconv.Itoa(layout.DB)+"/") || content.Answer[0].Notes != notes {
		t.Errorf("what %s holds of %d = %+v, want the one backup just taken", layout.PBSStorage, layout.DB, content.Answer)
	}
	fits(t, "/nodes/"+layout.Node+"/storage/"+layout.PBSStorage+"/content?content=backup", []pve.GetNodesByNodeStorageByStorageContentAnswer{})
}

// backupToken makes a token of pbsUser's that may back up into the namespace and do nothing more, as pbs-mcp's backup_token_create makes one, with
// the user and the namespace made first where they are not there. It is the token's id and its secret, and is removed when the test ends.
func backupToken(t *testing.T, name string) (id, secret string) {
	t.Helper()

	ctx := t.Context()
	trust, err := httpc.Certificate{Fingerprint: live.pbs.fingerprint}.TLS()
	if err != nil {
		t.Fatal(err)
	}
	server, err := pbs.Connect(live.pbs.address, live.pbs.token, client.WithTLS(trust))
	if err != nil {
		t.Fatal(err)
	}

	users, err := server.GetAccessUsers(ctx)
	if err != nil {
		t.Fatalf("listing the backup server's users: %v", err)
	}
	if !slices.ContainsFunc(users.Answer, func(u pbs.GetAccessUsersAnswer) bool { return u.Userid == pbsUser }) {
		if _, err := server.PostAccessUsers(ctx, pbs.PostAccessUsersRequest{Userid: pbsUser, Comment: "the cluster lab, from pve-mcp's live tests"}); err != nil {
			t.Fatalf("making the user %s: %v", pbsUser, err)
		}
	}
	spaces, err := server.GetAdminDatastoreByStoreNamespace(ctx, layout.PBSDatastore)
	if err != nil {
		t.Fatalf("listing the namespaces of %s: %v", layout.PBSDatastore, err)
	}
	if !slices.ContainsFunc(spaces.Answer, func(n pbs.GetAdminDatastoreByStoreNamespaceAnswer) bool { return n.Ns == layout.PBSNamespace }) {
		if _, err := server.PostAdminDatastoreByStoreNamespace(ctx, layout.PBSDatastore, pbs.PostAdminDatastoreByStoreNamespaceRequest{Name: layout.PBSNamespace}); err != nil {
			t.Fatalf("making the namespace %s: %v", layout.PBSNamespace, err)
		}
	}

	// a token may do no more than its user, so both are given the role, on the namespace alone
	place := "/datastore/" + layout.PBSDatastore + "/" + layout.PBSNamespace
	if _, err := server.PutAccessAcl(ctx, pbs.PutAccessAclRequest{Path: place, Role: "DatastoreBackup", AuthId: pbsUser}); err != nil {
		t.Fatalf("letting %s back up to %s: %v", pbsUser, place, err)
	}
	made, err := server.PostAccessUsersByUseridTokenByTokenName(ctx, pbsUser, name, pbs.PostAccessUsersByUseridTokenByTokenNameRequest{Comment: "the SDK's live tests"})
	if err != nil {
		t.Fatalf("making the token %s!%s: %v", pbsUser, name, err)
	}
	t.Cleanup(func() {
		if _, err := server.DeleteAccessUsersByUseridTokenByTokenName(context.WithoutCancel(ctx), pbsUser, name); err != nil {
			t.Errorf("removing the token %s!%s: %v", pbsUser, name, err)
		}
	})
	token, err := made.Record()
	if err != nil || token.Value == "" {
		t.Fatalf("the token %s!%s was made with no secret: %v", pbsUser, name, err)
	}
	if _, err := server.PutAccessAcl(ctx, pbs.PutAccessAclRequest{Path: place, Role: "DatastoreBackup", AuthId: token.Tokenid}); err != nil {
		t.Fatalf("letting %s back up to %s: %v", token.Tokenid, place, err)
	}

	return token.Tokenid, token.Value
}

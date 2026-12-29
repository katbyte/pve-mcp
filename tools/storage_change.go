package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// storageName is what PVE takes as a storage's name.
var storageName = regexp.MustCompile(`^[a-z][a-z0-9._-]*[a-z0-9]$`)

// fingerprintForm is a SHA-256 fingerprint as Proxmox writes one: 32 pairs of hexadecimal digits joined by colons.
var fingerprintForm = regexp.MustCompile(`^[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){31}$`)

// tokenSecret is an API token's secret as Proxmox Backup Server makes one: a UUID. Nothing else is taken from a secret file, so a file named by
// mistake, or by a request meant to send a file away, is refused without its contents going anywhere.
var tokenSecret = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// pbsTokenID is an API token's id as Proxmox Backup Server writes one, user@realm!name, with no secret after it.
var pbsTokenID = regexp.MustCompile(`^[^\s@!:=]+@[^\s@!:=]+![^\s@!:=]+$`)

// storageAddPBSIn is what adding a Proxmox Backup Server as a storage takes.
type storageAddPBSIn struct {
	Name        string   `json:"name"                jsonschema:"the storage's name in PVE, which backup jobs name it by: lower-case letters, digits, dots, dashes and underscores"`
	Server      string   `json:"server"              jsonschema:"the Proxmox Backup Server's address as the nodes reach it: a name or an IP address"`
	Datastore   string   `json:"datastore"           jsonschema:"the datastore the backups go to: pbs-mcp's datastore_create makes one"`
	Namespace   string   `json:"namespace,omitempty" jsonschema:"the namespace in the datastore the backups go to; the datastore's top unless given"`
	Port        int64    `json:"port,omitempty"      jsonschema:"its port; 8007 unless given"`
	Fingerprint string   `json:"fingerprint"         jsonschema:"the SHA-256 fingerprint of the server's certificate, which PVE trusts it by: pbs-mcp's server_info answers it"`
	Token       string   `json:"token"               jsonschema:"the API token PVE signs in with, by its id alone, user@realm!name: pbs-mcp's backup_token_create makes one that may only back up"`
	SecretFile  string   `json:"secret_file"         jsonschema:"the full path of a file on the machine this MCP server runs on that holds the token's secret, which pbs-mcp's backup_token_create writes: it is read and never answered"`
	Nodes       []string `json:"nodes,omitempty"     jsonschema:"the only nodes that use it; every node unless given"`
	DryRun      bool     `json:"dry_run,omitempty"   jsonschema:"say what would be done and do nothing"`
}

// pbsAsked refuses a backup server that would not work before the person at the client is asked about it. Their question shows the token and the
// secret file (ShownArguments), so a secret put in either by mistake must be refused first, and in words that do not repeat it.
func pbsAsked(_ context.Context, call mcpregistry.AskedCall) (mcpregistry.AskedCall, error) {
	var in storageAddPBSIn
	if err := json.Unmarshal(call.Arguments, &in); err != nil {
		return call, fmt.Errorf("the arguments did not read: %w", err)
	}

	return call, checkPBS(in)
}

// storageAddOut is what adding a storage did, and the storage as PVE has it after.
type storageAddOut struct {
	changed
	Storage *storageRow `json:"storage,omitempty" jsonschema:"the storage as it is now, with whether each node reaches it; none on a dry run"`
}

// secretFrom is the secret a file holds, and a note when the file is open to more than its owner.
func secretFrom(path string) (secret, note string, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", "", fmt.Errorf("the secret file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > 256 {
		return "", "", fmt.Errorf("%s is not a file holding an API token's secret, which is a UUID alone", path)
	}
	text, err := os.ReadFile(path) //nolint:gosec // G304: the caller names the file, and only a token's secret, a UUID, is taken from it
	if err != nil {
		return "", "", fmt.Errorf("the secret file: %w", err)
	}
	if secret = strings.TrimSpace(string(text)); !tokenSecret.MatchString(secret) {
		return "", "", fmt.Errorf("%s does not hold an API token's secret, which is a UUID alone, as pbs-mcp's backup_token_create writes it", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		note = fmt.Sprintf("the secret file %s can be read by others on this machine: chmod 600 it, or remove it now PVE holds the secret", path)
	}

	return secret, note, nil
}

// checkPBS refuses what PVE would refuse of a Proxmox Backup Server storage, saying what is wrong in a way PVE does not.
func checkPBS(in storageAddPBSIn) error {
	switch {
	case !storageName.MatchString(in.Name):
		return fmt.Errorf("%q is not a name PVE takes for a storage: lower-case letters, digits, dots, dashes and underscores, starting with a letter", in.Name)
	case strings.TrimSpace(in.Server) == "":
		return errors.New("server is required: the Proxmox Backup Server's address as the nodes reach it")
	case strings.TrimSpace(in.Datastore) == "":
		return errors.New("datastore is required: the datastore on the server the backups go to")
	case !fingerprintForm.MatchString(strings.TrimSpace(in.Fingerprint)):
		return fmt.Errorf("%q is not a SHA-256 fingerprint: it is 32 pairs of hexadecimal digits joined by colons, as pbs-mcp's server_info answers it", in.Fingerprint)
	case strings.ContainsAny(in.Token, ":="):
		return errors.New("the token is given with its secret: give its id alone, user@realm!name, and the secret in secret_file")
	case tokenSecret.MatchString(strings.TrimSpace(in.Token)):
		return errors.New("the token is given as its secret: give its id, user@realm!name, and the secret in secret_file")
	case !pbsTokenID.MatchString(strings.TrimSpace(in.Token)):
		return fmt.Errorf("%q is not an API token's id: it is user@realm!name, as pbs-mcp's backup_token_create answers it", in.Token)
	case strings.TrimSpace(in.SecretFile) == "":
		return errors.New("secret_file is required: a file holding the token's secret, which pbs-mcp's backup_token_create writes. A secret is never taken as an argument, as what a tool is given is kept in the chat")
	case !filepath.IsAbs(in.SecretFile):
		return errors.New("secret_file is the full path of the file that holds the token's secret, never the secret itself")
	case in.Port < 0 || in.Port > 65535:
		return fmt.Errorf("%d is not a port", in.Port)
	}

	return nil
}

// reached reads back a storage just added, and notes each node that cannot reach it.
func reached(ctx context.Context, r *registry, out *storageAddOut, name string) error {
	s, err := findStorage(ctx, r, name)
	if err != nil {
		return err
	}
	out.Storage = &s

	// what the cluster lists of a storage lags behind it being added, so each node is asked itself
	state, err := clusterOf(ctx, r.pve)
	if err != nil {
		return err
	}
	unreached := []string{}
	for _, n := range state.Nodes {
		if !n.Online || (len(s.Nodes) > 0 && !slices.Contains(s.Nodes, n.Name)) {
			continue
		}
		res, err := r.pve.GetNodesByNodeStorageByStorageStatus(ctx, n.Name, name)
		if err != nil || !bool(res.Active) {
			unreached = append(unreached, n.Name)
		}
	}
	if len(unreached) > 0 {
		out.noted("PVE has the storage, and %s cannot reach it yet: check the server's address, its fingerprint and the token's grants", strings.Join(unreached, ", "))
	}

	return nil
}

func registerStorageChanges(r *registry) {
	add(r, writeTool, &mcp.Tool{
		Name:        "storage_add_pbs",
		Description: "Add a Proxmox Backup Server as a storage the nodes back up to. Make the PBS side with pbs-mcp first: a datastore (datastore_create), then a token that may only back up to it (backup_token_create with secret_file), whose answer gives the token, datastore, namespace, port and fingerprint this takes. Give the server as the nodes reach it. The secret is read from that file and never answered. A storage of that name already set up the same way is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in storageAddPBSIn) (*mcp.CallToolResult, storageAddOut, error) {
		out := storageAddOut{Changes: []string{}, DryRun: in.DryRun}
		in.Name, in.Server, in.Datastore, in.Namespace = strings.TrimSpace(in.Name), strings.TrimSpace(in.Server), strings.TrimSpace(in.Datastore), strings.TrimSpace(in.Namespace)
		in.Fingerprint, in.Token = strings.TrimSpace(in.Fingerprint), strings.TrimSpace(in.Token)
		if err := checkPBS(in); err != nil {
			return nil, out, err
		}

		rows, err := storageRows(ctx, r)
		if err != nil {
			return nil, out, err
		}
		if at := slices.IndexFunc(rows, func(s storageRow) bool { return s.Storage == in.Name }); at >= 0 {
			s := rows[at]
			if s.Type == "pbs" && s.Server == in.Server && s.Datastore == in.Datastore && s.Namespace == in.Namespace {
				out.Storage = &s
				out.noted("nothing needed doing: %s is already the datastore %s on %s", in.Name, in.Datastore, in.Server)

				return nil, out, nil
			}

			return nil, out, fmt.Errorf("there is a storage named %s already, of kind %s: give the new one another name", in.Name, s.Type)
		}

		secret, note, err := secretFrom(in.SecretFile)
		if err != nil {
			return nil, out, err
		}
		where := in.Datastore
		if in.Namespace != "" {
			where += ", namespace " + in.Namespace
		}
		server := in.Server
		if in.Port != 0 {
			server += ":" + strconv.FormatInt(in.Port, 10)
		}

		if in.DryRun {
			out.did("would add the Proxmox Backup Server %s, datastore %s, as the storage %s, signing in as %s", "", server, where, in.Name, in.Token)

			return nil, out, nil
		}
		req := pve.PostStorageRequest{
			Storage: in.Name, Type: "pbs", Content: "backup", Server: in.Server, Port: in.Port, Datastore: in.Datastore, Namespace: in.Namespace,
			Fingerprint: in.Fingerprint, Username: in.Token, Password: secret, Nodes: strings.Join(in.Nodes, ","),
		}
		if _, err := r.pve.PostStorage(ctx, req); err != nil {
			return nil, out, fmt.Errorf("adding the storage %s: %w", in.Name, err)
		}
		out.did("", "added the Proxmox Backup Server %s, datastore %s, as the storage %s, signing in as %s", server, where, in.Name, in.Token)
		if note != "" {
			out.noted("%s", note)
		}

		err = reached(ctx, r, &out, in.Name)

		return nil, out, err
	})

	type storageRemoveIn struct {
		Storage string `json:"storage"           jsonschema:"the storage to take out of PVE's setup"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it; without this nothing is removed, and the answer says what would go"`
	}
	type storageRemoveOut struct {
		Storage string `json:"storage"`
		removal
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "storage_remove",
		Description: "Take a storage out of PVE's setup. What it holds is left where it is, on the server or in the folder, and PVE stops using it: the backup jobs that write to it fail, and guests with disks on it will not start. Without confirm it only says what would go.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in storageRemoveIn) (*mcp.CallToolResult, storageRemoveOut, error) {
		out := storageRemoveOut{Storage: strings.TrimSpace(in.Storage)}
		s, err := findStorage(ctx, r, out.Storage)
		if err != nil {
			return nil, out, err
		}

		out.goes("the storage %s from PVE's setup: what it holds stays where it is, and PVE no longer uses it", s.Storage)
		jobs, err := backupJobs(ctx, r)
		if err != nil {
			return nil, out, err
		}
		for _, j := range jobs {
			if j.Storage == s.Storage {
				out.goes("backup job %s writes to it, and fails until it is given another storage", j.ID)
			}
		}
		if err := disksOn(ctx, r, s, &out.removal); err != nil {
			return nil, out, err
		}
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}

		if _, err := r.pve.DeleteStorageByStorage(ctx, s.Storage); err != nil {
			return nil, out, fmt.Errorf("removing the storage %s: %w", s.Storage, err)
		}
		out.done()

		return nil, out, nil
	})
}

// disksOn notes each guest's disk a storage holds, which would not start once it is gone.
func disksOn(ctx context.Context, r *registry, s storageRow, out *removal) error {
	if !slices.Contains(s.Content, "images") && !slices.Contains(s.Content, "rootdir") {
		return nil
	}
	nodes, err := contentNodes(s, "")
	if err != nil {
		// a storage no node reaches holds nothing PVE can say
		return nil //nolint:nilerr // the removal goes ahead without the list of disks, which no node can give
	}

	each := client.EachItem(ctx, func(item pve.GetNodesByNodeStorageByStorageContentAnswer) error {
		if item.Content == "images" || item.Content == "rootdir" {
			out.goes("guest %d's disk %s is on it, and the guest will not start", item.Vmid, item.Volid)
		}

		return nil
	})
	for _, node := range nodes {
		if _, err := r.pve.GetNodesByNodeStorageByStorageContent(each, node, s.Storage); err != nil {
			return fmt.Errorf("listing what %s holds on %s: %w", s.Storage, node, err)
		}
	}

	return nil
}

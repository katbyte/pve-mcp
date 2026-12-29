package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/katbyte/pandorest/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The settings the whole cluster shares, datacenter.cfg: what is neither a guest's, a storage's nor a user's.

// clusterOptions are the cluster's settings as text, by PVE's names, read whole so a setting the client's record leaves out is kept too.
func clusterOptions(ctx context.Context, r *registry) (map[string]string, error) {
	var raw map[string]json.RawMessage
	if _, err := r.pve.GetClusterOptions(client.AnswerInto(ctx, &raw)); err != nil {
		return nil, fmt.Errorf("reading the cluster's settings: %w", err)
	}

	return settingsOf(raw), nil
}

func registerClusterOptions(r *registry) {
	type clusterOptionsOut struct {
		Options map[string]string `json:"options" jsonschema:"each setting made, by PVE's name, as cluster_options_set takes it; one not here is PVE's default"`
	}
	add(r, readTool, &mcp.Tool{
		Name:        "cluster_options_get",
		Description: "Read the settings the whole cluster shares (datacenter.cfg): the dashboard's keyboard and language, how guests migrate and over which network, what high availability does when a node shuts down, the ids new guests get, a web proxy, who mail comes from, tags, and the rest, by PVE's names. Only settings made are listed.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, clusterOptionsOut, error) {
		options, err := clusterOptions(ctx, r)
		delete(options, "digest")

		return nil, clusterOptionsOut{Options: options}, err
	})

	type clusterOptionsSetIn struct {
		Settings map[string]string `json:"settings,omitempty" jsonschema:"the settings to set, by PVE's names, as cluster_options_get gives them: {\"keyboard\": \"de\", \"migration\": \"type=insecure,network=192.0.2.0/24\", \"email_from\": \"pve@example.net\"}"`
		Remove   []string          `json:"remove,omitempty"   jsonschema:"settings to take away, by name, which puts PVE's default back: [\"http_proxy\"]"`
		DryRun   bool              `json:"dry_run,omitempty"  jsonschema:"say what would change and change nothing"`
	}
	type clusterOptionsSetOut struct {
		changed
		Options map[string]string `json:"options,omitempty" jsonschema:"each setting made once changed; none on a dry run"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "cluster_options_set",
		Description: "Change the settings the whole cluster shares, by PVE's names, as cluster_options_get gives them, or take one away to put PVE's default back. Each change is said with what it was. Settings already as asked are left alone.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in clusterOptionsSetIn) (*mcp.CallToolResult, clusterOptionsSetOut, error) {
		out := clusterOptionsSetOut{Changes: []string{}, DryRun: in.DryRun}
		settings, err := merged(in.Settings, nil)
		if err != nil {
			return nil, out, err
		}
		if len(settings) == 0 && len(in.Remove) == 0 {
			return nil, out, errors.New("give settings to set or remove to take away")
		}

		now, err := clusterOptions(ctx, r)
		if err != nil {
			return nil, out, err
		}
		send, err := out.changesTo(now, settings, in.Remove)
		if err != nil {
			return nil, out, err
		}
		if len(send) == 0 {
			out.noted("nothing needed doing: the cluster's settings are already as asked")

			return nil, out, nil
		}
		if in.DryRun {
			return nil, out, nil
		}

		if err := settingsCall(ctx, r.pve, http.MethodPut, "/cluster/options", send, nil); err != nil {
			return nil, out, fmt.Errorf("changing the cluster's settings: %w", err)
		}
		out.Options, err = clusterOptions(ctx, r)
		delete(out.Options, "digest")

		return nil, out, err
	})
}

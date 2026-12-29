package tools

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A node's support subscription: the key that opens the enterprise repository, which Proxmox checks.

// subscriptionRow is a node's subscription as Proxmox last checked it. Its key is never shown.
type subscriptionRow struct {
	Status   string `json:"status"              jsonschema:"active, notfound when there is none, or why it is not active: expired, invalid and the like"`
	Product  string `json:"product,omitempty"   jsonschema:"what it is, as Proxmox names it"`
	Level    string `json:"level,omitempty"     jsonschema:"c, b, s or p for community, basic, standard or premium"`
	Sockets  int64  `json:"sockets,omitempty"   jsonschema:"how many CPU sockets it covers"`
	Due      string `json:"next_due,omitempty"  jsonschema:"when it is next to be paid for"`
	Checked  string `json:"checked,omitempty"   jsonschema:"when Proxmox last checked it"`
	Message  string `json:"message,omitempty"   jsonschema:"what Proxmox said of it"`
	ServerID string `json:"server_id,omitempty" jsonschema:"the id Proxmox knows the node by, which a key is tied to"`
	key      string
}

// subscriptionOn is a node's subscription as Proxmox last checked it.
func subscriptionOn(ctx context.Context, r *registry, node string) (subscriptionRow, error) {
	res, err := r.pve.GetNodesByNodeSubscription(ctx, node)
	if err != nil {
		return subscriptionRow{}, fmt.Errorf("reading %s's subscription: %w", node, err)
	}
	row := subscriptionRow{Status: "notfound"}
	if s := res.Answer; s != nil {
		row = subscriptionRow{Status: s.Status, Product: s.Productname, Level: s.Level, Sockets: s.Sockets, Due: s.Nextduedate, Message: s.Message, ServerID: s.Serverid, key: s.Key}
		if s.Checktime > 0 {
			row.Checked = when(s.Checktime)
		}
	}

	return row, nil
}

func registerNodeSubscriptionTools(r *registry) {
	type subscriptionOut struct {
		changed
		Subscription *subscriptionRow `json:"subscription,omitempty" jsonschema:"the node's subscription once set, as Proxmox checked it; none on a dry run"`
	}
	type subscriptionSetIn struct {
		Node    string `json:"node"              jsonschema:"the node, as node_list names it"`
		KeyFile string `json:"key_file"          jsonschema:"a file on this machine holding the key on one line, kept out of the chat"`
		DryRun  bool   `json:"dry_run,omitempty" jsonschema:"say what would be done and send nothing"`
	}
	add(r, writeTool, &mcp.Tool{
		Name:        "node_subscription_set",
		Description: "Give a node its support subscription key, from a file, which opens the enterprise repository to it. The node sends the key to Proxmox to check, and the answer says what Proxmox said. A key it has already is left as it is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in subscriptionSetIn) (*mcp.CallToolResult, subscriptionOut, error) {
		out := subscriptionOut{Changes: []string{}, DryRun: in.DryRun}
		if err := nodeInCluster(ctx, r, in.Node); err != nil {
			return nil, out, err
		}
		if in.KeyFile == "" {
			return nil, out, fmt.Errorf("key_file is required: a file holding %s's subscription key on one line", in.Node)
		}
		key, note, err := passwordFrom(in.KeyFile)
		if err != nil {
			return nil, out, err
		}
		out.noted("%s", strings.ReplaceAll(note, "password", "key"))
		have, err := subscriptionOn(ctx, r, in.Node)
		if err != nil {
			return nil, out, err
		}
		if have.key == key {
			out.noted("nothing needed doing: %s has that key already", in.Node)
			out.Subscription = &have

			return nil, out, nil
		}

		out.did("would give %s the key in %s, which it sends to Proxmox to check", "gave %s the key in %s, which it sent to Proxmox to check", in.Node, in.KeyFile)
		if in.DryRun {
			return nil, out, nil
		}
		if _, err := r.pve.PutNodesByNodeSubscription(ctx, in.Node, pve.PutNodesByNodeSubscriptionRequest{Key: key}); err != nil {
			return nil, out, fmt.Errorf("giving %s its subscription key: %w", in.Node, err)
		}
		now, err := subscriptionOn(ctx, r, in.Node)
		out.Subscription = &now
		if err == nil && now.Status != "active" {
			out.noted("Proxmox says the subscription is %s: %s", now.Status, now.Message)
		}

		return nil, out, err
	})

	type subscriptionDeleteIn struct {
		Node    string `json:"node"              jsonschema:"the node, as node_list names it"`
		Confirm bool   `json:"confirm,omitempty" jsonschema:"remove it: without this the answer says what would go and removes nothing"`
	}
	type subscriptionDeleteOut struct {
		removal
		Node string `json:"node"`
	}
	add(r, deleteTool, &mcp.Tool{
		Name:        "node_subscription_delete",
		Description: "Take a node's support subscription key away, as before moving the key to another node; the enterprise repository is closed to it after. Without confirm the answer says what would go and removes nothing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in subscriptionDeleteIn) (*mcp.CallToolResult, subscriptionDeleteOut, error) {
		out := subscriptionDeleteOut{WouldGo: []string{}, Node: in.Node}
		if err := nodeInCluster(ctx, r, in.Node); err != nil {
			return nil, out, err
		}
		have, err := subscriptionOn(ctx, r, in.Node)
		switch {
		case err != nil:
			return nil, out, err
		case have.key == "" && have.Status == "notfound":
			out.Note = fmt.Sprintf("nothing needed doing: %s has no subscription key", in.Node)

			return nil, out, nil
		}

		out.goes("%s's subscription key (%s, %s)", in.Node, have.Status, cmp.Or(have.Product, "no product named"))
		if !in.Confirm {
			out.Note = "nothing was removed: confirm removes it"

			return nil, out, nil
		}
		if _, err := r.pve.DeleteNodesByNodeSubscription(ctx, in.Node); err != nil {
			return nil, out, fmt.Errorf("taking %s's subscription key away: %w", in.Node, err)
		}
		out.done()

		return nil, out, nil
	})
}

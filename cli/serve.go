package cli

import (
	"errors"

	"github.com/katbyte/go-kt/clog"
	"github.com/katbyte/go-kt/mcp/server"
	"github.com/katbyte/go-kt/version"
	"github.com/katbyte/pve-mcp/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

func serveCmd(f *FlagData) *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Run the MCP server (stdio by default, HTTP with --listen)",
		Long: `Runs the MCP server for AI clients such as Claude Code.

Without --listen it speaks MCP over stdio: register it in .mcp.json with the PVE_* environment variables set. With --listen (PVE_LISTEN, e.g. :8080)
it serves the Streamable HTTP transport at /mcp instead, for an always-on deployment. --auth-token (PVE_AUTH_TOKEN) is then required, and clients
must send "Authorization: Bearer <token>"; to serve with no token at all, which lets anyone who can reach the port use every tool, say so with
--allow-no-auth (PVE_ALLOW_NO_AUTH=true).

Every tool only reads unless --enable-write (PVE_ENABLE_WRITE=true) is given, and none deletes without --enable-delete beside it. --ask
(PVE_ASK=true) beside them has each call of a tool they load ask the person at the client first; a client that cannot ask is refused those calls.

The PVE is not asked anything at start: one that is down is something the tools report, not a reason to have no tools.`,
		Args: cobra.NoArgs,
		// the version comes first, so that a start that is refused still says what refused it
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			announce("pve-mcp %s starting", versionLine())

			return f.connection(cmd)
		},
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true

			opts, err := f.ToolOptions()
			if err != nil {
				return err
			}
			// an open port is refused before the PVE is asked anything; stdio has no port to guard
			if f.Serve.Listen != "" {
				if err := server.CheckAuth(f.Serve); err != nil {
					return err
				}
			}
			c, err := f.NewClient()
			if err != nil {
				return err
			}
			if opts.Root, err = f.Root(); err != nil {
				return err
			}

			srv := mcp.NewServer(&mcp.Implementation{
				Name:    "pve",
				Title:   "Proxmox VE",
				Version: version.Version,
			}, &mcp.ServerOptions{Instructions: server.Instructions(tools.Instructions...), Capabilities: server.FixedTools(), SchemaCache: mcp.NewSchemaCache()})

			registered, err := tools.RegisterAll(srv, c, opts)
			if err != nil {
				return err
			}
			clog.Log.Infof("registered %d tools for the PVE at %s", len(registered), c.Client.BaseURL)

			return server.Run(cmd.Context(), srv, f.Serve)
		},
	}
}

// connection fills the settings, and refuses a start with no PVE to ask: an address and a token, before anything is asked.
func (f *FlagData) connection(cmd *cobra.Command) error {
	if err := f.load(cmd); err != nil {
		return err
	}

	if f.Server == "" {
		return errors.New("server parameter can't be empty")
	}
	if f.Token == "" && f.TokenFile == "" {
		return errors.New("token parameter can't be empty (or give token-file)")
	}

	return nil
}

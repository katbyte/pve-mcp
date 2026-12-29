// Package cli implements the pve-mcp command line interface: the commands, and the settings each takes.
package cli

import (
	"fmt"
	"strings"

	"github.com/katbyte/go-kt/text"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/tools"
	"github.com/spf13/cobra"
)

func Make() *cobra.Command {
	root := &cobra.Command{
		Use:   "pve-mcp [command]",
		Short: "pve-mcp is an MCP server and CLI for looking after a Proxmox VE cluster",
		Long: `An MCP server (and CLI) for looking after a Proxmox VE cluster from an AI client such as Claude Code.
Complete documentation is available at https://github.com/katbyte/pve-mcp`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Run \"pve-mcp help\" for more information about available pve-mcp commands.")

			return nil
		},
	}

	f := configureFlags(root)

	root.AddCommand(serveCmd(f))
	root.AddCommand(toolsCmd(f))
	root.AddCommand(infoCmd(f))

	root.AddCommand(&cobra.Command{
		Use:           "version",
		Short:         "Print the version number of pve-mcp",
		Long:          `Print the version number of pve-mcp`,
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		Run: func(cmd *cobra.Command, _ []string) {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "pve-mcp "+versionLine())
		},
	})

	return root
}

func infoCmd(f *FlagData) *cobra.Command {
	return &cobra.Command{
		Use:           "info",
		Short:         "Check the connection and the token, and print the PVE's version",
		Long:          `Connects to the configured PVE with the API token and prints the version it runs and the cluster it is in: the way to find out that the address, the certificate and the token are right.`,
		Args:          cobra.NoArgs,
		PreRunE:       func(cmd *cobra.Command, _ []string) error { return f.connection(cmd) },
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true

			c, err := f.NewClient()
			if err != nil {
				return err
			}
			address := c.Client.BaseURL

			v, err := c.GetVersion(cmd.Context())
			if client.IsUnauthorized(err) {
				return fmt.Errorf("the PVE at %s answers, and will not take the API token: %w", address, err)
			}
			if err != nil {
				return fmt.Errorf("the PVE at %s could not be asked: %w", address, err)
			}

			// a node on its own is in no cluster, and a token that may not see the cluster's state is not told its name
			where := "a node on its own"
			if status, err := c.GetClusterStatus(cmd.Context()); err == nil {
				for _, s := range status.Answer {
					if s.Type == "cluster" {
						where = fmt.Sprintf("cluster %s of %d nodes", s.Name, s.Nodes)
					}
				}
			}

			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Proxmox VE %s at %s, %s\n", v.Answer.Version, address, where)

			return nil
		},
	}
}

func toolsCmd(f *FlagData) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tools",
		Short: "List the tools and toolsets, and what the current flags would register",
		Long: `Lists every tool pve-mcp would register with the current flags, grouped by toolset, with its kind (read, write or delete) and what it does.

Needs no PVE: it reports what would be registered, not what a PVE accepts.

  pve-mcp tools                               # the default sets (core and audit), reads only
  pve-mcp tools --toolsets all                # every tool that only reads
  pve-mcp tools --toolsets all --enable-write # and the ones that change something
  pve-mcp tools --enable-write --ask          # the default sets, each change asking you first
  pve-mcp tools -q                            # names only`,
		Args:          cobra.NoArgs,
		PreRunE:       func(cmd *cobra.Command, _ []string) error { return f.load(cmd) },
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			out := cmd.OutOrStdout()
			quiet, _ := cmd.Flags().GetBool("quiet")

			opts, err := f.ToolOptions()
			if err != nil {
				return err
			}
			list, err := tools.Describe(opts)
			if err != nil {
				return err
			}

			if quiet {
				for _, t := range list {
					_, _ = fmt.Fprintln(out, t.Name)
				}

				return nil
			}

			byset := map[string][]tools.ToolInfo{}
			counts := map[string]int{}
			asks := 0
			for _, t := range list {
				byset[t.Toolset] = append(byset[t.Toolset], t)
				counts[t.Kind]++
				if t.Asks {
					asks++
				}
			}

			for _, set := range tools.ToolsetOrder {
				in := byset[set]
				if len(in) == 0 {
					continue
				}
				_, _ = fmt.Fprintf(out, "\n%s (%d)\n", set, len(in))
				for _, t := range in {
					kind := t.Kind
					if t.Asks {
						kind += ", asks"
					}
					_, _ = fmt.Fprintf(out, "  %-32s %-13s %s\n", t.Name, kind, text.FirstSentence(t.Description))
				}
			}
			_, _ = fmt.Fprintf(out, "\n%d tools: %d read, %d write, %d delete", len(list), counts["read"], counts["write"], counts["delete"])
			if asks > 0 {
				_, _ = fmt.Fprintf(out, "; %d ask the person at the client before each call", asks)
			}
			_, _ = fmt.Fprintln(out)
			switch {
			case !f.Tools.EnableWrite:
				_, _ = fmt.Fprintln(out, "only tools that read are listed; --enable-write registers the ones that change something, and --enable-delete beside it the ones that delete. --ask beside them has each ask first")
			case !f.Tools.EnableDelete && f.Tools.Ask:
				_, _ = fmt.Fprintln(out, "delete tools are hidden; --enable-delete registers them, each asking first too")
			case !f.Tools.EnableDelete:
				_, _ = fmt.Fprintln(out, "delete tools are hidden; --enable-delete registers them")
			default:
			}
			_, _ = fmt.Fprintf(out, "\ntoolsets: all, %s\n", strings.Join(tools.ToolsetNames(), ", "))
			_, _ = fmt.Fprintf(out, "families: %s\n", strings.Join(tools.FamilyNames(), ", "))
			_, _ = fmt.Fprintf(out, "select with --toolsets / PVE_TOOLSETS; core is always included. Default is %s - use --toolsets all for every tool. --allow-tools adds tools to the sets by name, and with no --toolsets registers only the tools it names; --deny-tools takes tools away.\n", strings.Join(DefaultToolsets, ","))

			return nil
		},
	}
	cmd.Flags().BoolP("quiet", "q", false, "print tool names only")

	return cmd
}

// Package main implements pve-mcp, an MCP server and CLI for looking after a Proxmox VE cluster.
package main

import (
	"os"

	"github.com/gookit/color"
	"github.com/katbyte/go-kt/clog"
	"github.com/katbyte/pve-mcp/cli"
)

// main sets no log level: the settings do, from PVE_LOG as the flags are made, and from --log or LOG in the settings file once they are read.
func main() {
	if err := cli.Make().Execute(); err != nil {
		clog.Log.Error(color.Sprintf("<red>pve-mcp:</> %v", err))

		os.Exit(1)
	}

	os.Exit(0)
}

// Command pandorest generates sdk/pve from the description Proxmox VE gives of its own API, with github.com/katbyte/pandorest: the description is
// imported into definitions under api-defs, fixing what it gets wrong on the way (see workarounds), and the client is written from those.
//
// It is run from the repository root, as the make targets do:
//
//	go run ./sdk/pandorest import     # the description -> api-defs/pve-<version>/
//	go run ./sdk/pandorest generate   # the definitions -> sdk/pve
//	go run ./sdk/pandorest diff       # what a newer description changes
//	go run ./sdk/pandorest check      # the definitions match the description, and every call has a method in sdk/pve
package main

import (
	"github.com/katbyte/pandorest"
	"github.com/katbyte/pve-mcp/sdk/pandorest/workarounds"
)

func main() {
	pandorest.Main(pandorest.Config{Services: workarounds.Services, Workarounds: workarounds.All})
}

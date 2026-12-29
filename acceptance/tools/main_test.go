//go:build acceptance

// Package tools_test runs every MCP tool against a real PVE: the throwaway one .scripts/testenv.sh installs in a virtual machine and sets up as
// acceptance/layout says. The run fails when a registered tool was never seen to answer, and when a tool says a secret it was given.
//
//	make testacc-tools                                                  # a PVE made, set up, tested and removed
//
//	eval "$(make testenv-up)" && go test -tags acceptance ./acceptance/tools/...   # or against one that is up
package tools_test

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(runSuite(m)) }

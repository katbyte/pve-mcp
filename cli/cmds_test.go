package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/pve-mcp/sdk/pvetest"
	"github.com/katbyte/pve-mcp/tools"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// the commands, as they are typed
const (
	cmdInfo  = "info"
	cmdServe = "serve"
	cmdTools = "tools"
)

// isolate keeps a developer's own settings out of a run: with a real PVE configured in ~/.pve-mcp or the environment, info would ask it.
func isolate(t *testing.T, home string) {
	t.Helper()

	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())

	// a variable set to nothing is one not set
	f := configureFlags(&cobra.Command{Use: toolName})
	f.flags.VisitAll(func(flag *pflag.Flag) { t.Setenv(f.from.EnvName(flag.Name), "") })
}

// run executes the command tree the binary builds, beside an empty home folder, and returns what it printed.
func run(t *testing.T, args ...string) (string, error) {
	t.Helper()

	return runAt(t, t.TempDir(), args...)
}

// runAt is run beside a home folder of the test's own, for one with a settings file in it.
func runAt(t *testing.T, home string, args ...string) (string, error) {
	t.Helper()

	isolate(t, home)

	root := Make()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()

	return out.String(), err
}

// canned is a canned PVE that answers info, as a node on its own.
func canned(t *testing.T) *pvetest.Server {
	t.Helper()

	p := pvetest.New(t)
	p.Answer("GET /version", `{"version":"9.3.1","release":"9.3"}`)
	p.Answer("GET /cluster/status", `[{"type":"node","name":"pve1","online":1,"local":1}]`)

	return p
}

//nolint:paralleltest // the environment and the home folder are the process's, and run sets both
func TestMakeBuildsTheCommands(t *testing.T) {
	out, err := run(t, "--help")
	if err != nil {
		t.Fatalf("--help: %v", err)
	}
	for _, want := range []string{cmdInfo, cmdServe, cmdTools, "version"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is missing from --help:\n%s", want, out)
		}
	}

	out, err = run(t)
	if err != nil || !strings.Contains(out, "pve-mcp help") {
		t.Errorf("bare invocation = %q, %v", out, err)
	}
}

//nolint:paralleltest // the environment and the home folder are the process's, and run sets both
func TestVersionCommand(t *testing.T) {
	out, err := run(t, "version")
	if err != nil || !strings.HasPrefix(out, "pve-mcp ") {
		t.Errorf("version = %q, %v", out, err)
	}
}

// A command that talks to the PVE refuses to start without an address and a token, before anything is asked.
//
//nolint:paralleltest // the environment and the home folder are the process's, and run sets both
func TestInfoNeedsAnAddressAndAToken(t *testing.T) {
	_, err := run(t, "info")
	if err == nil || !strings.Contains(err.Error(), "server") {
		t.Errorf("info with nothing configured = %v, want a complaint about server", err)
	}

	_, err = run(t, "info", "--server", testServer)
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Errorf("info with no token = %v, want a complaint about token", err)
	}
}

// info is how someone finds out their settings are right, so it goes the whole way: reach the node, know it by its certificate, send the token,
// and print what it runs and the cluster it is in.
//
//nolint:paralleltest // the environment and the home folder are the process's, and run sets both
func TestInfoPrintsTheVersionAndTheCluster(t *testing.T) {
	p := canned(t)

	out, err := run(t, "info", "--server", p.URL, "--token", pvetest.Token, "--fingerprint", p.Fingerprint())
	if err != nil || out != "Proxmox VE 9.3.1 at "+p.URL+", a node on its own\n" {
		t.Errorf("info = %q, %v", out, err)
	}

	p.Answer("GET /cluster/status", `[{"type":"cluster","name":"lab","nodes":3,"quorate":1},{"type":"node","name":"pve1","online":1}]`)
	out, err = run(t, "info", "--server", p.URL, "--token", pvetest.Token, "--fingerprint", p.Fingerprint())
	if err != nil || !strings.HasSuffix(out, ", cluster lab of 3 nodes\n") {
		t.Errorf("info in a cluster = %q, %v", out, err)
	}
}

// The node can be known by its certificate's fingerprint, by the authority that signed it, or not at all; one shown nothing to trust it by is
// refused, and the token is never in what is said.
//
//nolint:paralleltest // the environment and the home folder are the process's, and run sets both
func TestInfoTrustsTheNodeOnlyAsToldTo(t *testing.T) {
	p := canned(t)
	caFile := filepath.Join(t.TempDir(), "pve.pem")
	if err := os.WriteFile(caFile, p.CertificatePEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := pvetest.Token[strings.Index(pvetest.Token, "=")+1:]

	if _, err := run(t, "info", "--server", p.URL, "--token", pvetest.Token); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("info shown a certificate nothing trusts = %v, want it refused, and the token not quoted", err)
	}
	if _, err := run(t, "info", "--server", p.URL, "--token", pvetest.Token, "--fingerprint", strings.Repeat("AB:", 31)+"AB"); err == nil {
		t.Error("info with another certificate's fingerprint was taken")
	}
	if _, err := run(t, "info", "--server", p.URL, "--token", pvetest.Token, "--fingerprint", "not-a-fingerprint"); err == nil || !strings.Contains(err.Error(), "32 pairs of hex digits") {
		t.Errorf("info with a fingerprint that is not one = %v", err)
	}
	for _, how := range [][]string{{"--ca-file", caFile}, {"--skip-certificate-check"}} {
		if _, err := run(t, append([]string{"info", "--server", p.URL, "--token", pvetest.Token}, how...)...); err != nil {
			t.Errorf("info with %v: %v", how, err)
		}
	}
}

// The token can come from a file, as a secret is handed to a container, but not from a file and a flag at once; one PVE will not take is said to
// be the token's fault, without quoting it.
//
//nolint:paralleltest // the environment and the home folder are the process's, and run sets both
func TestInfoTakesTheTokenFromAFileAndSaysWhenItIsRefused(t *testing.T) {
	p := canned(t)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(pvetest.Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := run(t, "info", "--server", p.URL, "--token-file", tokenFile, "--fingerprint", p.Fingerprint()); err != nil {
		t.Errorf("info with the token in a file: %v", err)
	}
	if _, err := run(t, "info", "--server", p.URL, "--token", pvetest.Token, "--token-file", tokenFile, "--fingerprint", p.Fingerprint()); err == nil || !strings.Contains(err.Error(), "given twice") {
		t.Errorf("info with a token and a token file = %v", err)
	}
	if _, err := run(t, "info", "--server", p.URL, "--token-file", filepath.Join(t.TempDir(), "none"), "--fingerprint", p.Fingerprint()); err == nil || !strings.Contains(err.Error(), "reading the API token file") {
		t.Errorf("info with a token file that is not there = %v", err)
	}

	refused := pvetest.New(t)
	refused.Unauthorized()
	const wrong = "mcp@pve!read=00000000-0000-0000-0000-000000000000"
	_, err := run(t, "info", "--server", refused.URL, "--token", wrong, "--fingerprint", refused.Fingerprint())
	if err == nil || !strings.Contains(err.Error(), "will not take the API token") || strings.Contains(err.Error(), "00000000-0000") {
		t.Errorf("info with a token PVE will not take = %v, want it said, without the token", err)
	}
}

// Every command that reads a setting reads the file in the home folder, and none reads one in the folder it is started in. A name in the file that is
// no setting stops each of them, said alone without the usage after it, and version, which reads none, still runs.
//
//nolint:paralleltest // the environment and the home folder are the process's, and run sets both
func TestCommandsReadTheSettingsFile(t *testing.T) {
	storageTool, auditTool := tools.Toolsets["storage"][0], tools.Toolsets["audit"][0]

	home := t.TempDir()
	write(t, home, settingsFile, "TOOLSETS=storage\n")
	out, err := runAt(t, home, cmdTools, "-q")
	if listed := strings.Fields(out); err != nil || !slices.Contains(listed, storageTool) || slices.Contains(listed, auditTool) {
		t.Errorf("tools beside a file naming the storage set listed %v, %v", listed, err)
	}

	// runAt starts each command in an empty folder, so a file is written there after it is made
	isolate(t, t.TempDir())
	write(t, ".", settingsFile, "TOOLSETS=storage\n")
	root := Make()
	var here bytes.Buffer
	root.SetOut(&here)
	root.SetArgs([]string{cmdTools, "-q"})
	if err := root.Execute(); err != nil || slices.Contains(strings.Fields(here.String()), storageTool) {
		t.Errorf("a settings file in the folder started in was read: %v\n%s", err, here.String())
	}

	wrong := t.TempDir()
	path := write(t, wrong, settingsFile, "SERVER="+testServer+"\nTOKEN="+testToken+"\nREAD_ONLY=true\n")
	for _, args := range [][]string{{cmdTools}, {cmdInfo}, {cmdServe}} {
		if out, err := runAt(t, wrong, args...); err == nil || !strings.Contains(err.Error(), "READ_ONLY in "+path+" names no setting") || strings.Contains(out, "Usage:") {
			t.Errorf("%v beside a file holding READ_ONLY = %v, want it stopped naming the setting and the file alone\n%s", args, err, out)
		}
	}
	if out, err := runAt(t, wrong, "version"); err != nil || !strings.HasPrefix(out, "pve-mcp ") {
		t.Errorf("version beside a wrong settings file = %q, %v", out, err)
	}
}

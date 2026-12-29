package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/clog"
	"github.com/katbyte/go-kt/pointer"
	"github.com/katbyte/pve-mcp/tools"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

const (
	testServer = "pve1.example.net"
	testToken  = "mcp@pve!read=4f6e1d2c-3b4a-5f6e-9e8a-1d2c3b4a5f6e" //nolint:gosec // G101: a made-up token, and no real one
	shortPrint = "AB:CD"
	caPEM      = "/etc/pve-ca.pem"
	allSets    = "all"
	// settingsFile is the settings file's name in the home folder
	settingsFile = ".pve-mcp"
	// on is how a switch is turned on outside the command line
	on = "true"
	// stopTools is a pattern of tools to leave out
	stopTools = "*_stop"
)

// load reads a command line as the binary does and fills the rest of the settings from the environment given and the settings file in home.
// Reading the settings is go-kt's and tested there; what is tested here is that every setting of this tool is read that way.
func load(t *testing.T, home string, env map[string]string, args ...string) (*FlagData, error) {
	t.Helper()

	root := &cobra.Command{Use: toolName}
	f := configureFlags(root)
	f.from.Home = home
	f.from.Getenv = func(name string) (string, bool) {
		value, set := env[name]

		return value, set
	}
	if err := root.ParseFlags(args); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}

	err := f.load(root)

	return f, err
}

// write writes a file in dir and answers its path.
func write(t *testing.T, dir, name, body string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

// Each setting reaches its field from the command line, from the environment and from the settings file, spelled there as the environment spells
// it without PVE_: a setting left out of one is one that silently does nothing there.
func TestEachSettingIsReadFromAFlagTheEnvironmentAndTheHomeFile(t *testing.T) {
	t.Parallel()

	for _, s := range []struct {
		flag, value string
		got         func(*FlagData) bool
	}{
		{"server", testServer, func(f *FlagData) bool { return f.Server == testServer }},
		{"token", testToken, func(f *FlagData) bool { return f.Token == testToken }},
		{"token-file", "/etc/pve.token", func(f *FlagData) bool { return f.TokenFile == "/etc/pve.token" }},
		{"fingerprint", shortPrint, func(f *FlagData) bool { return f.Fingerprint == shortPrint }},
		{"ca-file", caPEM, func(f *FlagData) bool { return f.CAFile == caPEM }},
		{"skip-certificate-check", on, func(f *FlagData) bool { return f.SkipCertificateCheck }},
		{"root-password-file", "/etc/pve-root", func(f *FlagData) bool { return f.RootPasswordFile == "/etc/pve-root" }},
		{"enable-write", on, func(f *FlagData) bool { return f.Tools.EnableWrite }},
		{"enable-delete", on, func(f *FlagData) bool { return f.Tools.EnableDelete }},
		{"ask", on, func(f *FlagData) bool { return f.Tools.Ask }},
		{"toolsets", "core,all", func(f *FlagData) bool { return slices.Equal(f.Tools.Toolsets, []string{"core", allSets}) }},
		{"allow-tools", "guest_*", func(f *FlagData) bool { return slices.Equal(f.Tools.Allow, []string{"guest_*"}) }},
		{"deny-tools", stopTools, func(f *FlagData) bool { return slices.Equal(f.Tools.Deny, []string{stopTools}) }},
		{"listen", testListen, func(f *FlagData) bool { return f.Serve.Listen == testListen }},
		{"auth-token", testBearer, func(f *FlagData) bool { return f.Serve.AuthToken == testBearer }},
		{"allow-no-auth", on, func(f *FlagData) bool { return f.Serve.AllowNoAuth }},
	} {
		name := strings.ToUpper(strings.ReplaceAll(s.flag, "-", "_"))
		home := t.TempDir()
		write(t, home, settingsFile, name+"="+s.value+"\n")

		for way, got := range map[string]func() (*FlagData, error){
			"--" + s.flag:                  func() (*FlagData, error) { return load(t, t.TempDir(), nil, "--"+s.flag+"="+s.value) },
			"PVE_" + name:                  func() (*FlagData, error) { return load(t, t.TempDir(), map[string]string{"PVE_" + name: s.value}) },
			name + " in ~/" + settingsFile: func() (*FlagData, error) { return load(t, home, nil) },
		} {
			if f, err := got(); err != nil || !s.got(f) {
				t.Errorf("%s=%s did not reach its field: %v", way, s.value, err)
			}
		}
	}
}

// How much is logged is read the same three ways, and a word that is no level stops the start. Loading sets the process's log, so this does not run
// in parallel, and it puts the level back.
//
//nolint:paralleltest // the log's level is the process's, and loading sets it
func TestHowMuchIsLoggedIsReadFromAFlagTheEnvironmentAndTheHomeFile(t *testing.T) {
	was := clog.Log.GetLevel()
	t.Cleanup(func() { clog.Log.SetLevel(was) })

	const logVar = "PVE_LOG"

	home := t.TempDir()
	write(t, home, settingsFile, "LOG=info\n")
	for _, c := range []struct {
		way, home string
		env       map[string]string
		args      []string
		want      logrus.Level
	}{
		{"--log", t.TempDir(), nil, []string{"--log", "debug"}, logrus.DebugLevel},
		{logVar, t.TempDir(), map[string]string{logVar: "TRACE"}, nil, logrus.TraceLevel},
		{"LOG in ~/" + settingsFile, home, nil, nil, logrus.InfoLevel},
	} {
		clog.Log.SetLevel(logrus.ErrorLevel)
		if _, err := load(t, c.home, c.env, c.args...); err != nil || clog.Log.GetLevel() != c.want {
			t.Errorf("%s: the log is at %s, %v; want %s", c.way, clog.Log.GetLevel(), err, c.want)
		}
	}

	if _, err := load(t, t.TempDir(), map[string]string{logVar: "loud"}); err == nil || !strings.Contains(err.Error(), "is not a value --log takes") {
		t.Errorf("PVE_LOG=loud = %v, want the start stopped", err)
	}
}

// With no settings file and nothing in the environment, nothing is set: the tool only reads, over stdio, and asks no PVE.
func TestNothingIsSetByDefault(t *testing.T) {
	t.Parallel()

	f, err := load(t, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if f.Server != "" || f.Token != "" || f.TokenFile != "" || f.SkipCertificateCheck || f.Tools.EnableWrite || f.Tools.EnableDelete || f.Tools.Ask || f.Serve.Listen != "" || f.Serve.AllowNoAuth {
		t.Errorf("flags = %+v, want nothing set", pointer.From(f))
	}
	if f.Serve.Name != toolName || f.Serve.EnvPrefix != envPrefix {
		t.Errorf("the server is named %q with variables behind %q", f.Serve.Name, f.Serve.EnvPrefix)
	}
}

// --config names a settings file to read in place of the one in home, and a name in either that is no setting stops the start, without the value
// beside it. --read-only was a setting once: a file that still holds it is told so, and not quietly left to do nothing.
func TestTheSettingsFile(t *testing.T) {
	t.Parallel()

	home, elsewhere := t.TempDir(), t.TempDir()
	write(t, home, settingsFile, "SERVER=from-home\nTOKEN=from-home\n")
	named := write(t, elsewhere, "work", "SERVER="+testServer+"\n")

	for name, how := range map[string]struct {
		env  map[string]string
		args []string
	}{
		"the flag":     {nil, []string{"--config", named}},
		"the variable": {map[string]string{"PVE_CONFIG": named}, nil},
	} {
		if f, err := load(t, home, how.env, how.args...); err != nil || f.Server != testServer || f.Token != "" {
			t.Errorf("a file named by %s: server %q, token set %t, %v; want the named file alone", name, f.Server, f.Token != "", err)
		}
	}

	for name, body := range map[string]string{"READ_ONLY": "SERVER=" + testServer + "\nREAD_ONLY=true\n", "API_TOKEN": "API_TOKEN=" + testToken + "\n"} {
		wrong := t.TempDir()
		path := write(t, wrong, settingsFile, body)
		if _, err := load(t, wrong, nil); err == nil || !strings.Contains(err.Error(), name+" in "+path+" names no setting") || strings.Contains(err.Error(), testToken) {
			t.Errorf("a file holding %s: %v, want the start stopped naming it and the file, and not the value", name, err)
		}
	}
}

// A session only reads unless it is told otherwise, and with no toolset asked for gets the default set; an allow list alone is the whole choice.
// Deletes and asking are changes, so each is refused with writes off, naming this tool's variable.
func TestToolOptionsReadUntilToldOtherwise(t *testing.T) {
	t.Parallel()

	options := func(args ...string) (tools.Options, error) {
		f, err := load(t, t.TempDir(), nil, args...)
		if err != nil {
			t.Fatalf("load with %v: %v", args, err)
		}

		return f.ToolOptions()
	}

	if opts, err := options(); err != nil || opts.EnableWrite || opts.EnableDelete || opts.Ask || !slices.Equal(opts.Toolsets, DefaultToolsets) {
		t.Errorf("with nothing said the options are %+v, %v", opts, err)
	}
	if opts, err := options("--allow-tools", coreTool); err != nil || len(opts.Toolsets) != 0 || !slices.Equal(opts.Allow, []string{coreTool}) {
		t.Errorf("an allow list alone = %+v, %v, want it to choose from every tool", opts, err)
	}
	if opts, err := options("--enable-write", "--enable-delete", "--ask", "--toolsets", allSets, "--deny-tools", stopTools); err != nil || !opts.EnableWrite || !opts.EnableDelete || !opts.Ask || !slices.Equal(opts.Toolsets, []string{allSets}) || !slices.Equal(opts.Deny, []string{stopTools}) {
		t.Errorf("everything asked for = %+v, %v", opts, err)
	}

	for _, alone := range []string{"--enable-delete", "--ask"} {
		if _, err := options(alone); err == nil || !strings.Contains(err.Error(), alone+" needs --enable-write (PVE_ENABLE_WRITE=true)") {
			t.Errorf("%s with writes off = %v", alone, err)
		}
	}
}

// NewClient is where a connection that cannot work is caught, before anything is asked of the PVE: no server, no token, a token not written as PVE
// writes one, an address without TLS, and certificate settings that cannot be used.
func TestAConnectionThatCannotWorkIsRefusedBeforeAnythingIsAsked(t *testing.T) {
	t.Parallel()

	for _, f := range []*FlagData{
		{},
		{Server: testServer},
		{Server: testServer, Token: "not-a-token"},
		{Server: "http://" + testServer, Token: testToken},
		{Server: testServer, Token: testToken, CAFile: "no-such-file.pem"},
		{Server: testServer, Token: testToken, Fingerprint: shortPrint},
	} {
		if _, err := f.NewClient(); err == nil {
			t.Errorf("%+v was taken", pointer.From(f))
		}
	}

	for _, f := range []*FlagData{
		{Server: testServer, Token: testToken},
		{Server: "https://" + testServer + ":8006", Token: testToken, SkipCertificateCheck: true},
		{Server: testServer, Token: testToken, Fingerprint: "AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89"},
	} {
		if _, err := f.NewClient(); err != nil {
			t.Errorf("%+v was refused: %v", pointer.From(f), err)
		}
	}
}

// root's password is read from its file only when one is given, with the line's end taken off and nothing else, and a file that cannot be read or is
// empty is refused before the server starts rather than when a cluster tool is first called.
func TestRootsPasswordIsReadFromItsFile(t *testing.T) {
	t.Parallel()

	if root, err := (&FlagData{Server: testServer}).Root(); err != nil || root != nil {
		t.Errorf("with no file root is %+v, %v", root, err)
	}

	dir := t.TempDir()
	file := filepath.Join(dir, "root")
	if err := os.WriteFile(file, []byte(" two words \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := (&FlagData{Server: testServer, RootPasswordFile: file}).Root()
	if err != nil || root == nil || root.Password != " two words " || root.Server != testServer || root.Trust == nil {
		t.Errorf("root is %+v, %v", root, err)
	}

	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range []*FlagData{{Server: testServer, RootPasswordFile: empty}, {Server: testServer, RootPasswordFile: filepath.Join(dir, "none")}, {Server: testServer, RootPasswordFile: file, Fingerprint: shortPrint}} {
		if _, err := f.Root(); err == nil {
			t.Errorf("%+v was taken", pointer.From(f))
		}
	}
}

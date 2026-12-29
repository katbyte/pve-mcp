package cli

import (
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/katbyte/go-kt/clog"
	"github.com/katbyte/go-kt/httpc"
	"github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/go-kt/mcp/server"
	"github.com/katbyte/go-kt/settings"
	"github.com/katbyte/pandorest/client"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/katbyte/pve-mcp/tools"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	toolName = "pve-mcp"
	// envPrefix starts every environment variable the tool reads: PVE_SERVER for --server
	envPrefix = "PVE"
)

// FlagData is every setting the tool takes. The command line fills what was typed, and load the rest from the environment and the settings file.
type FlagData struct {
	Server               string
	Token                string
	TokenFile            string
	Fingerprint          string
	CAFile               string
	SkipCertificateCheck bool
	RootPasswordFile     string

	// Tools is which tools a session gets and Serve is how the server is reached: the settings every server shares, declared by go-kt
	Tools registry.Selection
	Serve server.Options

	// flags holds every setting, and from says where one not typed comes from
	flags *pflag.FlagSet
	from  settings.From
}

func configureFlags(root *cobra.Command) *FlagData {
	pflags := root.PersistentFlags()
	f := &FlagData{Serve: server.Options{Name: toolName, EnvPrefix: envPrefix}, flags: pflags, from: settings.From{Prefix: envPrefix, File: "." + toolName}}

	pflags.StringVarP(&f.Server, "server", "s", "", "the PVE node to ask, e.g. pve1.example.net or https://pve1.example.net:8006: any node of a cluster answers for all of it")
	pflags.StringVarP(&f.Token, "token", "t", "", "a PVE API token as PVE shows it, user@realm!name=secret (consider exporting to PVE_TOKEN instead)")
	pflags.StringVar(&f.TokenFile, "token-file", "", "a file holding the API token, in place of --token")
	pflags.StringVar(&f.Fingerprint, "fingerprint", "", "the SHA-256 fingerprint of the node's certificate, as its dashboard shows it under System, Certificates: for the certificate PVE made itself")
	pflags.StringVar(&f.CAFile, "ca-file", "", "a PEM file of the certificate authority that signed the node's certificate, for a node given one made out to its name")
	pflags.BoolVar(&f.SkipCertificateCheck, "skip-certificate-check", false, "take whatever certificate the node shows: nothing then says it is the node that answers")
	pflags.StringVar(&f.RootPasswordFile, "root-password-file", "", "a file holding root@pam's password, for what PVE lets only root do and takes no token for: making a cluster, adding a node to one, removing one")

	registry.Flags(pflags, &f.Tools, "groups of tools to register: all, "+strings.Join(tools.ToolsetOrder, ", ")+" (core and audit by default; core is always included), or a resource family like guest")
	server.Flags(pflags, &f.Serve)
	settings.Flags(pflags, f.from)

	return f
}

// load fills every setting not typed on the command line from the environment, or else from the settings file. A command that reads a setting
// calls it first; one that reads none, as version, still runs beside a settings file that is wrong. A setting that is wrong is said alone, with no
// list of every flag after it.
func (f *FlagData) load(cmd *cobra.Command) error {
	if err := settings.Load(f.flags, f.from); err != nil {
		cmd.SilenceUsage = true

		return err
	}

	return nil
}

// token is the API token as given, from --token or the file --token-file names.
func (f *FlagData) token() (string, error) {
	if f.TokenFile == "" {
		return f.Token, nil
	}
	if f.Token != "" {
		return "", errors.New("the API token is given twice, as token and as token-file: give one")
	}

	text, err := os.ReadFile(f.TokenFile)
	if err != nil {
		return "", fmt.Errorf("reading the API token file: %w", err)
	}

	return strings.TrimSpace(string(text)), nil
}

// NewClient is a client for the configured PVE, which says what it does in the process's log at the level --log sets, with the token hidden.
// Nothing is asked of the PVE until a call is made.
func (f *FlagData) NewClient() (*pve.Client, error) {
	token, err := f.token()
	if err != nil {
		return nil, err
	}

	trust, err := f.trust()
	if err != nil {
		return nil, err
	}

	return pve.Connect(f.Server, token, client.WithLog(clog.Log), client.WithTLS(trust))
}

// trust is how the node's certificate is checked.
func (f *FlagData) trust() (*tls.Config, error) {
	t, err := httpc.Certificate{Fingerprint: f.Fingerprint, CAFile: f.CAFile, SkipCheck: f.SkipCertificateCheck}.TLS()
	if err != nil {
		return nil, fmt.Errorf("the certificate settings: %w", err)
	}

	return t, nil
}

// Root is root's password from --root-password-file, for the tools only root may use, or nil when no file is given.
func (f *FlagData) Root() (*tools.Root, error) {
	if f.RootPasswordFile == "" {
		return nil, nil
	}

	text, err := os.ReadFile(f.RootPasswordFile)
	if err != nil {
		return nil, fmt.Errorf("reading root's password file: %w", err)
	}
	password := strings.TrimRight(string(text), "\r\n")
	if password == "" {
		return nil, fmt.Errorf("root's password file %s is empty", f.RootPasswordFile)
	}
	trust, err := f.trust()
	if err != nil {
		return nil, err
	}

	return &tools.Root{Password: password, Server: f.Server, Trust: trust}, nil
}

// DefaultToolsets is what the binary registers when neither --toolsets nor --allow-tools is given: enough to know which cluster this is, what runs
// on it and what is wrong with it, and nothing that writes. Every tool's definition is spent from a client's context before a question is asked, so
// the rest is asked for with --toolsets, or --toolsets all for everything.
var DefaultToolsets = []string{"core", "audit"}

// ToolOptions maps the flags onto the tool registration options. A session only reads unless --enable-write says otherwise. An allow list with no
// --toolsets is the whole choice: it already says which tools to load, so the default set is not added to it. Beside --toolsets it adds its tools to
// the sets.
func (f *FlagData) ToolOptions() (tools.Options, error) {
	if err := f.Tools.Check(envPrefix); err != nil {
		return tools.Options{}, err
	}
	sel := f.Tools.WithDefaultSets(DefaultToolsets...)

	return tools.Options{
		EnableWrite:  sel.EnableWrite,
		EnableDelete: sel.EnableDelete,
		Ask:          sel.Ask,
		Toolsets:     sel.Toolsets,
		Allow:        sel.Allow,
		Deny:         sel.Deny,
	}, nil
}

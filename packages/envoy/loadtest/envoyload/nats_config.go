package envoyload

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/nats-io/nats-server/v2/conf"
)

//go:embed nats/nats.conf.tmpl
var natsConfTemplate string

const (
	advisorySubject    = "$JS.EVENT.ADVISORY.API"
	auditAccount       = "AUDIT"
	noJetStreamAccount = "NOJS"
	loopbackHost       = "127.0.0.1"
	includeKey         = "$include"
)

var (
	bareVariable = regexp.MustCompile(`(?m)^([ \t]*"[^"\n]+"[ \t]*:[ \t]*)\$([A-Za-z_][A-Za-z0-9_]*)([ \t]*,?[ \t]*)$`)
	includeLine  = regexp.MustCompile(`(?m)"\$include": ("(?:[^"\\]|\\.)*"),?$`)
	chartHeader  = regexp.MustCompile(`(?m)^# nats\.conf\.tmpl: .* chart nats/nats (\S+)\n# \(archive sha256 ([0-9a-f]{64})\),$`)
)

type chartArchive struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func renderedChart() chartArchive {
	header := chartHeader.FindStringSubmatch(natsConfTemplate)
	return chartArchive{Path: "infra/internal/natschart/nats-" + header[1] + ".tgz", SHA256: header[2]}
}

// ServerConfigOptions is what one server of the harness's NATS cluster changes in the chart's
// render. Each server listens on loopback.
type ServerConfigOptions struct {
	ServerName      string
	ClusterName     string
	ClientPort      int
	ClusterPort     int
	MonitorPort     int
	ProfPort        int
	StoreDir        string
	PIDFile         string
	Routes          []string
	IncludeNOJS     bool
	MaxConsumers    int
	AuthIncludePath string
	AccountUsers    map[string][]string
}

// RenderServerConfig is baseTemplate, the chart's render (natsConfTemplate), with one server's
// name, loopback host and ports, pid file, cluster name, host, port and routes, and JetStream store
// directory, and the options' NOJS account, max_consumers and users. It keeps every other key of
// the render: the accounts, their exports and imports, max_payload and system_account among them.
// The config is the render as nats-server's parser reads it, encoded as JSON, which that parser
// reads too.
func RenderServerConfig(baseTemplate string, opts ServerConfigOptions) (string, error) {
	if err := opts.validate(); err != nil {
		return "", err
	}
	cfg, err := parseNATSConf(baseTemplate)
	if err != nil {
		return "", err
	}
	cluster, err := renderBlock(cfg, "cluster")
	if err != nil {
		return "", err
	}
	jetstream, err := renderBlock(cfg, "jetstream")
	if err != nil {
		return "", err
	}
	accounts, err := accountBlocks(cfg)
	if err != nil {
		return "", err
	}

	cfg["server_name"] = opts.ServerName
	cfg["host"] = loopbackHost
	cfg["port"] = opts.ClientPort
	cfg["http_port"] = opts.MonitorPort
	cfg["prof_port"] = opts.ProfPort
	if opts.PIDFile == "" {
		delete(cfg, "pid_file")
	} else {
		cfg["pid_file"] = opts.PIDFile
	}
	if opts.ClusterName != "" {
		cluster["name"] = opts.ClusterName
	}
	cluster["host"] = loopbackHost
	cluster["port"] = opts.ClusterPort
	cluster["routes"] = opts.Routes
	jetstream["store_dir"] = opts.StoreDir

	if opts.MaxConsumers > 0 {
		for _, account := range accounts {
			if limits, ok := account["jetstream"].(map[string]any); ok {
				limits["max_consumers"] = opts.MaxConsumers
			}
		}
	}

	if opts.IncludeNOJS {
		if _, ok := accounts[noJetStreamAccount]; ok {
			return "", fmt.Errorf("the render already has an account %s", noJetStreamAccount)
		}
		audit, ok := accounts[auditAccount]
		if !ok {
			return "", fmt.Errorf("the render has no account %s to import %s's advisories", auditAccount, noJetStreamAccount)
		}
		imports, ok := audit["imports"].([]any)
		if _, set := audit["imports"]; set && !ok {
			return "", fmt.Errorf("account %s: imports is a %T, not a list", auditAccount, audit["imports"])
		}
		nojs := map[string]any{"exports": []any{map[string]any{
			"stream":   advisorySubject,
			"accounts": []any{auditAccount},
		}}}
		accounts[noJetStreamAccount] = nojs
		cfg["accounts"].(map[string]any)[noJetStreamAccount] = nojs
		audit["imports"] = append(imports, map[string]any{
			"prefix": noJetStreamAccount,
			"stream": map[string]any{"account": noJetStreamAccount, "subject": advisorySubject},
		})
	}

	for _, name := range slices.Sorted(maps.Keys(opts.AccountUsers)) {
		account, ok := accounts[name]
		if !ok {
			return "", fmt.Errorf("AccountUsers names account %s, which the config does not have", name)
		}
		if _, ok := account["users"]; ok {
			return "", fmt.Errorf("account %s already has users in the render", name)
		}
		users := make([]any, 0, len(opts.AccountUsers[name]))
		for _, user := range opts.AccountUsers[name] {
			users = append(users, map[string]any{"user": user})
		}
		account["users"] = users
	}
	if opts.AuthIncludePath != "" {
		for name, account := range accounts {
			account[includeKey] = filepath.Join(opts.AuthIncludePath, name+".conf")
		}
	}

	var out bytes.Buffer
	fmt.Fprintf(&out, "# nats.conf of server %s: nats/nats.conf.tmpl, the chart's render, with this server's\n", opts.ServerName)
	out.WriteString("# name, ports, routes and store directory (envoyload.RenderServerConfig).\n")
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cfg); err != nil {
		return "", fmt.Errorf("encoding server %s's config: %w", opts.ServerName, err)
	}
	return includeLine.ReplaceAllString(out.String(), "include ${1};"), nil
}

func (o ServerConfigOptions) validate() error {
	if o.ServerName == "" || strings.ContainsFunc(o.ServerName, unicode.IsSpace) {
		return fmt.Errorf("ServerName %q is empty or holds a space", o.ServerName)
	}
	if strings.ContainsFunc(o.ClusterName, unicode.IsSpace) {
		return fmt.Errorf("ClusterName %q holds a space", o.ClusterName)
	}
	seen := map[int]string{}
	for _, p := range []struct {
		name string
		port int
	}{
		{"ClientPort", o.ClientPort},
		{"ClusterPort", o.ClusterPort},
		{"MonitorPort", o.MonitorPort},
		{"ProfPort", o.ProfPort},
	} {
		if p.port < 1 || p.port > 65535 {
			return fmt.Errorf("%s %d is not a port from 1 to 65535", p.name, p.port)
		}
		if other, ok := seen[p.port]; ok {
			return fmt.Errorf("%s and %s are both port %d", other, p.name, p.port)
		}
		seen[p.port] = p.name
	}
	if o.StoreDir == "" {
		return errors.New("StoreDir is empty")
	}
	if len(o.Routes) == 0 {
		return errors.New("the options name no route: a server of the cluster dials at least one other")
	}
	for _, route := range o.Routes {
		if u, err := url.Parse(route); err != nil || (u.Scheme != "nats" && u.Scheme != "tls") || u.Host == "" {
			return fmt.Errorf("route %q is not a nats:// or tls:// URL with a host", route)
		}
	}
	if o.MaxConsumers < 0 {
		return fmt.Errorf("MaxConsumers %d is below 0", o.MaxConsumers)
	}
	if o.AuthIncludePath != "" && len(o.AccountUsers) > 0 {
		return errors.New("AuthIncludePath and AccountUsers are both set; set one")
	}
	if filepath.IsAbs(o.AuthIncludePath) {
		return fmt.Errorf("AuthIncludePath %s is absolute; nats-server reads an include relative to the config's directory", o.AuthIncludePath)
	}
	accountOf := map[string]string{}
	for _, account := range slices.Sorted(maps.Keys(o.AccountUsers)) {
		for _, user := range o.AccountUsers[account] {
			if user == "" {
				return fmt.Errorf("AccountUsers gives account %s an empty user name", account)
			}
			if other, ok := accountOf[user]; ok {
				return fmt.Errorf("AccountUsers gives user %s to both %s and %s", user, other, account)
			}
			accountOf[user] = account
		}
	}
	return nil
}

func parseNATSConf(text string) (map[string]any, error) {
	cfg, err := conf.Parse(bareVariable.ReplaceAllString(text, `${1}"$$${2}"${3}`))
	if err != nil {
		return nil, fmt.Errorf("parsing the NATS config: %w", err)
	}
	return cfg, nil
}

func renderBlock(cfg map[string]any, key string) (map[string]any, error) {
	block, ok := cfg[key].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the render has no %s block", key)
	}
	return block, nil
}

func accountBlocks(cfg map[string]any) (map[string]map[string]any, error) {
	accounts, ok := cfg["accounts"].(map[string]any)
	if !ok {
		return nil, errors.New("the config has no accounts block")
	}
	blocks := make(map[string]map[string]any, len(accounts))
	for name, v := range accounts {
		block, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("account %s is a %T, not a block", name, v)
		}
		blocks[name] = block
	}
	return blocks, nil
}

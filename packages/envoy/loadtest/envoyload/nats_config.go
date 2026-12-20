package envoyload

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/nats-io/nats-server/v2/conf"
)

// natsConfTemplate is nats/nats.conf.tmpl: the nats.conf chart nats/nats 2.15.1 renders from
// nats/values.yaml, which nats/render.sh writes. RenderServerConfig gives each server of the
// harness's NATS cluster this render with that server's name, ports, routes and store directory.
//
//go:embed nats/nats.conf.tmpl
var natsConfTemplate string

const (
	// advisorySubject is the subject of JetStream's API advisories. Every account but AUDIT
	// exports it to AUDIT, and AUDIT imports each account's under that account's name as prefix,
	// so one subscription in AUDIT sees every account's advisories and which account each came
	// from.
	advisorySubject = "$JS.EVENT.ADVISORY.API"
	auditAccount    = "AUDIT"
	// noJetStreamAccount is the control runs' account without JetStream, which RenderServerConfig
	// adds on IncludeNOJS.
	noJetStreamAccount = "NOJS"
	// loopbackHost is the address each server of the harness's cluster listens on: the three
	// servers share the driver's pod.
	loopbackHost = "127.0.0.1"
	// includeKey marks an include in the config RenderServerConfig encodes, as the chart's
	// $include key does in its render: the key and its path become `include "PATH";`.
	includeKey = "$include"
)

var (
	// bareVariable matches a `"key": $NAME` line of the chart's render, whose value the server
	// reads from its environment, as the chart's `"server_name": $SERVER_NAME`.
	bareVariable = regexp.MustCompile(`(?m)^([ \t]*"[^"\n]+"[ \t]*:[ \t]*)\$([A-Za-z_][A-Za-z0-9_]*)([ \t]*,?[ \t]*)$`)
	// includeLine matches the line encoding gives an includeKey and its path.
	includeLine = regexp.MustCompile(`(?m)"\$include": ("(?:[^"\\]|\\.)*"),?$`)
)

// AccountInventory is one account of a rendered nats.conf.
type AccountInventory struct {
	// Name is the account's name.
	Name string
	// JetStream is whether the account has JetStream.
	JetStream bool
	// SystemAccount is whether the account is the config's system_account.
	SystemAccount bool
	// ExportsAuditToAudit is whether the account exports the stream of JetStream's API
	// advisories ($JS.EVENT.ADVISORY.API) to AUDIT, by name.
	ExportsAuditToAudit bool
	// ImportsAuditFrom is each account whose advisory stream this account imports, each under
	// that account's name as prefix, sorted.
	ImportsAuditFrom []string
}

// ParseRenderedAccounts reads a rendered nats.conf, the chart's render or a server's config, with
// nats-server's own config parser, and returns each of its accounts, sorted by name, and its
// system_account. A value that is a bare variable, as the chart's `"server_name": $SERVER_NAME`,
// reads as that variable's text, so the parse does not depend on the environment. An import of
// the advisory stream under a prefix other than the exporting account's name is an error: the
// subscription in AUDIT could not tell that account's advisories from another's.
func ParseRenderedAccounts(text string) ([]AccountInventory, string, error) {
	cfg, err := parseNATSConf(text)
	if err != nil {
		return nil, "", err
	}
	system := ""
	if v, ok := cfg["system_account"]; ok {
		if system, ok = v.(string); !ok {
			return nil, "", fmt.Errorf("system_account is a %T, not an account name", v)
		}
	}
	accounts, err := accountBlocks(cfg)
	if err != nil {
		return nil, "", err
	}
	if _, ok := accounts[system]; system != "" && !ok {
		return nil, "", fmt.Errorf("system_account %s is no account of the config", system)
	}
	inventory := make([]AccountInventory, 0, len(accounts))
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		account := accounts[name]
		entry := AccountInventory{Name: name, SystemAccount: name == system}
		if entry.JetStream, err = accountJetStream(account["jetstream"]); err != nil {
			return nil, "", fmt.Errorf("account %s: %w", name, err)
		}
		if entry.ExportsAuditToAudit, err = exportsAdvisoriesToAudit(account["exports"]); err != nil {
			return nil, "", fmt.Errorf("account %s: %w", name, err)
		}
		if entry.ImportsAuditFrom, err = advisoryImports(account["imports"]); err != nil {
			return nil, "", fmt.Errorf("account %s: %w", name, err)
		}
		inventory = append(inventory, entry)
	}
	return inventory, system, nil
}

// ServerConfigOptions is what one server of the harness's NATS cluster changes in the chart's
// render. Each server listens on loopback.
type ServerConfigOptions struct {
	// ServerName is the server's server_name, unique in the cluster.
	ServerName string
	// ClusterName is the cluster's name, the same on each server; empty keeps the render's.
	ClusterName string
	// ClientPort is the server's client port.
	ClientPort int
	// ClusterPort is the port of the server's cluster listener, which the other servers' routes
	// dial.
	ClusterPort int
	// MonitorPort is the server's http_port.
	MonitorPort int
	// ProfPort is the server's prof_port.
	ProfPort int
	// StoreDir is the server's JetStream store_dir.
	StoreDir string
	// PIDFile is the server's pid_file; empty gives the server none, since the render's is the
	// path in the chart's pod.
	PIDFile string
	// Routes are the cluster URLs the server dials, at least one: nats://127.0.0.1:PORT of the
	// other servers' cluster listeners, or of the delay proxies before them.
	Routes []string
	// ClusterAdvertise, where set, is the HOST:PORT the server tells its peers its routes reach it
	// at, which a peer that learns of it from another's gossip dials: on a native run its route
	// delay proxy's.
	ClusterAdvertise string
	// MaxFileStore, where above 0, is the server's JetStream max_file_store in bytes in place of
	// the chart's: on a native run nativeStorage's.
	MaxFileStore int64
	// IncludeNOJS adds the control runs' account NOJS, without JetStream, which exports the
	// advisory stream to AUDIT, and AUDIT's import of that stream under prefix NOJS.
	IncludeNOJS bool
	// MaxConsumers, when above 0, replaces max_consumers in each account whose jetstream block
	// sets limits.
	MaxConsumers int
	// AuthIncludePath, when set, is a directory relative to the directory of the server's config
	// (nats-server reads an include relative to the file that holds it): each account's block
	// includes AuthIncludePath/ACCOUNT.conf, which must exist and holds that account's users.
	AuthIncludePath string
	// AccountUsers, when set, gives each named account its users, each a user entry with that
	// name alone. It and AuthIncludePath exclude each other.
	AccountUsers map[string][]string
	// NativeAccounts, when set, is an accounts block (nativeaccounts.Accounts) whose accounts the
	// config adds beside the render's: a native run's store and session accounts, with their nkey
	// users. No account of it may share a name with one of the render.
	NativeAccounts string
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
	if opts.ClusterAdvertise != "" {
		cluster["advertise"] = opts.ClusterAdvertise
	}
	jetstream["store_dir"] = opts.StoreDir
	if opts.MaxFileStore > 0 {
		jetstream["max_file_store"] = opts.MaxFileStore
	}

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
	if opts.NativeAccounts != "" {
		added, err := parseNATSConf(opts.NativeAccounts)
		if err != nil {
			return "", fmt.Errorf("the native accounts: %w", err)
		}
		native, ok := added["accounts"].(map[string]any)
		if !ok || len(native) == 0 {
			return "", errors.New("the native accounts hold no accounts block")
		}
		all := cfg["accounts"].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(native)) {
			if _, taken := all[name]; taken {
				return "", fmt.Errorf("the native account %s is an account of the render already", name)
			}
			all[name] = native[name]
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

// validate refuses options a server of the cluster cannot start with.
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
	if _, _, err := net.SplitHostPort(o.ClusterAdvertise); o.ClusterAdvertise != "" && err != nil {
		return fmt.Errorf("ClusterAdvertise %q is no HOST:PORT: %w", o.ClusterAdvertise, err)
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

// parseNATSConf reads text with nats-server's config parser, each bare variable read as its text.
func parseNATSConf(text string) (map[string]any, error) {
	cfg, err := conf.Parse(bareVariable.ReplaceAllString(text, `${1}"$$${2}"${3}`))
	if err != nil {
		return nil, fmt.Errorf("parsing the NATS config: %w", err)
	}
	return cfg, nil
}

// renderBlock is the block the render holds under key.
func renderBlock(cfg map[string]any, key string) (map[string]any, error) {
	block, ok := cfg[key].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the render has no %s block", key)
	}
	return block, nil
}

// accountBlocks is each account block of the config's accounts, by name.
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

// accountJetStream is whether an account's jetstream value gives it JetStream, read as
// nats-server reads it: a block of limits, a bool, or enabled or disabled.
func accountJetStream(v any) (bool, error) {
	switch v := v.(type) {
	case nil:
		return false, nil
	case bool:
		return v, nil
	case map[string]any:
		return true, nil
	case string:
		switch strings.ToLower(v) {
		case "enabled", "enable":
			return true, nil
		case "disabled", "disable":
			return false, nil
		}
	}
	return false, fmt.Errorf("jetstream is %v, not a block, a bool, enabled or disabled", v)
}

// exportsAdvisoriesToAudit is whether exports holds an export of the advisory stream that names
// AUDIT among its accounts.
func exportsAdvisoriesToAudit(v any) (bool, error) {
	exports, err := blockList(v, "exports")
	if err != nil {
		return false, err
	}
	for i, export := range exports {
		if export["stream"] != advisorySubject {
			continue
		}
		accounts, ok := export["accounts"].([]any)
		if _, set := export["accounts"]; set && !ok {
			return false, fmt.Errorf("exports[%d]: accounts is a %T, not a list", i, export["accounts"])
		}
		if slices.Contains(accounts, any(auditAccount)) {
			return true, nil
		}
	}
	return false, nil
}

// advisoryImports is each account whose advisory stream imports imports, sorted; each import's
// prefix must be that account's name.
func advisoryImports(v any) ([]string, error) {
	imports, err := blockList(v, "imports")
	if err != nil {
		return nil, err
	}
	var from []string
	for i, imp := range imports {
		raw, ok := imp["stream"]
		if !ok {
			continue
		}
		stream, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("imports[%d]: stream is a %T, not a block", i, raw)
		}
		if stream["subject"] != advisorySubject {
			continue
		}
		account, _ := stream["account"].(string)
		if account == "" {
			return nil, fmt.Errorf("imports[%d] imports %s from no account", i, advisorySubject)
		}
		if prefix, _ := imp["prefix"].(string); prefix != account {
			return nil, fmt.Errorf("imports[%d] imports %s from %s under prefix %q, not %q", i, advisorySubject, account, prefix, account)
		}
		from = append(from, account)
	}
	slices.Sort(from)
	return from, nil
}

// blockList is v, a list of blocks, or nothing where v is unset.
func blockList(v any, what string) ([]map[string]any, error) {
	if v == nil {
		return nil, nil
	}
	items, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s is a %T, not a list", what, v)
	}
	blocks := make([]map[string]any, 0, len(items))
	for i, item := range items {
		block, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s[%d] is a %T, not a block", what, i, item)
		}
		blocks = append(blocks, block)
	}
	return blocks, nil
}

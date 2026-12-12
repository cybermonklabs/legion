package envoyload

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"
)

// testServerOptions are the options of server i (0 to 2) of a cluster on loopback: ports no
// other server has, a store directory and pid file of its own, and a route to each other server's
// cluster port.
func testServerOptions(i int, nojs bool) ServerConfigOptions {
	routes := make([]string, 0, 2)
	for j := range 3 {
		if j != i {
			routes = append(routes, fmt.Sprintf("nats://127.0.0.1:%d", 16220+j))
		}
	}
	return ServerConfigOptions{
		ServerName:  fmt.Sprintf("nats-%d", i),
		ClusterName: "envoyload",
		ClientPort:  14220 + i,
		ClusterPort: 16220 + i,
		MonitorPort: 18220 + i,
		ProfPort:    16060 + i,
		StoreDir:    fmt.Sprintf("/run/envoyload/nats-%d/jetstream", i),
		PIDFile:     fmt.Sprintf("/run/envoyload/nats-%d/nats.pid", i),
		Routes:      routes,
		IncludeNOJS: nojs,
	}
}

// testBlock is the block m holds under key.
func testBlock(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	block, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("%s is a %T, not a block", key, m[key])
	}
	return block
}

// asJSON is v as indented JSON, for a failure's message.
func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("encoding %v: %v", v, err)
	}
	return string(b)
}

func TestEveryAccountOfTheRenderHasAnAuditSubscription(t *testing.T) {
	t.Parallel()
	withNOJS, err := RenderServerConfig(natsConfTemplate, testServerOptions(0, true))
	if err != nil {
		t.Fatalf("RenderServerConfig with IncludeNOJS: %v", err)
	}
	for _, tc := range []struct {
		name     string
		conf     string
		accounts []string
	}{
		{"the chart's render", natsConfTemplate, []string{"AUDIT", "ENVOY", "SYS"}},
		{"server nats-0's config with NOJS", withNOJS, []string{"AUDIT", "ENVOY", "NOJS", "SYS"}},
	} {
		accounts, system, err := ParseRenderedAccounts(tc.conf)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if system != "SYS" {
			t.Errorf("%s: system_account is %q, not SYS", tc.name, system)
		}
		names := make([]string, 0, len(accounts))
		for _, account := range accounts {
			names = append(names, account.Name)
		}
		if !slices.Equal(names, tc.accounts) {
			t.Fatalf("%s: the accounts are %v, not %v", tc.name, names, tc.accounts)
		}
		others := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == "AUDIT" })
		for _, account := range accounts {
			if account.JetStream != (account.Name == "ENVOY") {
				t.Errorf("%s: account %s has JetStream %t; only ENVOY has it", tc.name, account.Name, account.JetStream)
			}
			if account.SystemAccount != (account.Name == "SYS") {
				t.Errorf("%s: account %s is the system account %t; only SYS is", tc.name, account.Name, account.SystemAccount)
			}
			if account.Name == "AUDIT" {
				if account.ExportsAuditToAudit {
					t.Errorf("%s: AUDIT exports %s to itself", tc.name, advisorySubject)
				}
				if !slices.Equal(account.ImportsAuditFrom, others) {
					t.Errorf("%s: AUDIT imports %s, each under its account's name, from %v, not from every other account %v",
						tc.name, advisorySubject, account.ImportsAuditFrom, others)
				}
				continue
			}
			if !account.ExportsAuditToAudit {
				t.Errorf("%s: account %s does not export %s to AUDIT", tc.name, account.Name, advisorySubject)
			}
			if len(account.ImportsAuditFrom) > 0 {
				t.Errorf("%s: account %s, not AUDIT, imports %s from %v", tc.name, account.Name, advisorySubject, account.ImportsAuditFrom)
			}
		}
	}

	// The parse sees each way an account can lose its subscription: an export that does not name
	// AUDIT, and an import under a prefix that is not the exporting account's name.
	accounts, _, err := ParseRenderedAccounts(`accounts: {
  A: {exports: [{stream: "$JS.EVENT.ADVISORY.API", accounts: [B]}]}
  B: {}
}`)
	if err != nil {
		t.Fatalf("an export to B: %v", err)
	}
	if accounts[0].Name != "A" || accounts[0].ExportsAuditToAudit {
		t.Errorf("an export of %s to B alone reads as %+v, which exports it to AUDIT", advisorySubject, accounts[0])
	}
	if _, _, err := ParseRenderedAccounts(`accounts: {
  A: {exports: [{stream: "$JS.EVENT.ADVISORY.API", accounts: [AUDIT]}]}
  AUDIT: {imports: [{stream: {account: A, subject: "$JS.EVENT.ADVISORY.API"}, prefix: B}]}
}`); err == nil {
		t.Errorf("ParseRenderedAccounts accepted AUDIT's import of A's %s under prefix B", advisorySubject)
	}
}

// wantServerConfig is the chart's render as nats-server's parser reads it, with what each server
// changes: its name, loopback host and ports, pid file, cluster name, host, port and routes, store
// directory, and on IncludeNOJS the account NOJS and AUDIT's import of NOJS's advisories.
func wantServerConfig(t *testing.T, opts ServerConfigOptions) map[string]any {
	t.Helper()
	want, err := parseNATSConf(natsConfTemplate)
	if err != nil {
		t.Fatal(err)
	}
	want["server_name"] = opts.ServerName
	want["host"] = "127.0.0.1"
	want["port"] = int64(opts.ClientPort)
	want["http_port"] = int64(opts.MonitorPort)
	want["prof_port"] = int64(opts.ProfPort)
	want["pid_file"] = opts.PIDFile
	cluster := testBlock(t, want, "cluster")
	cluster["name"] = opts.ClusterName
	cluster["host"] = "127.0.0.1"
	cluster["port"] = int64(opts.ClusterPort)
	routes := make([]any, 0, len(opts.Routes))
	for _, route := range opts.Routes {
		routes = append(routes, route)
	}
	cluster["routes"] = routes
	testBlock(t, want, "jetstream")["store_dir"] = opts.StoreDir
	if opts.IncludeNOJS {
		accounts := testBlock(t, want, "accounts")
		accounts["NOJS"] = map[string]any{"exports": []any{map[string]any{
			"stream":   advisorySubject,
			"accounts": []any{"AUDIT"},
		}}}
		audit := testBlock(t, accounts, "AUDIT")
		imports, _ := audit["imports"].([]any)
		audit["imports"] = append(imports, map[string]any{
			"prefix": "NOJS",
			"stream": map[string]any{"account": "NOJS", "subject": advisorySubject},
		})
	}
	return want
}

func TestTheNATSConfigIsTheChartsRenderWithEachServersPortsAndRoutes(t *testing.T) {
	t.Parallel()
	chart, err := parseNATSConf(natsConfTemplate)
	if err != nil {
		t.Fatal(err)
	}
	// The keys nats/values.yaml merges into the render, which each server's config keeps.
	if got := chart["max_payload"]; got != int64(1048576) {
		t.Errorf("the chart's render has max_payload %v, not 1048576", got)
	}
	if got := chart["system_account"]; got != "SYS" {
		t.Errorf("the chart's render has system_account %v, not SYS", got)
	}
	for _, key := range []string{"cluster", "jetstream", "accounts"} {
		testBlock(t, chart, key)
	}

	for _, nojs := range []bool{false, true} {
		for i := range 3 {
			opts := testServerOptions(i, nojs)
			rendered, err := RenderServerConfig(natsConfTemplate, opts)
			if err != nil {
				t.Fatalf("server %s (NOJS %t): %v", opts.ServerName, nojs, err)
			}
			// nats-server's own parser reads the config, with no variable left for the environment.
			got, err := conf.Parse(rendered)
			if err != nil {
				t.Fatalf("server %s's config (NOJS %t) does not parse: %v\n%s", opts.ServerName, nojs, err, rendered)
			}
			if want := wantServerConfig(t, opts); !reflect.DeepEqual(got, want) {
				t.Errorf("server %s's config (NOJS %t) is not the chart's render with its name, ports, routes and store directory:\ngot  %s\nwant %s",
					opts.ServerName, nojs, asJSON(t, got), asJSON(t, want))
			}
			cluster := testBlock(t, got, "cluster")
			if got["host"] != "127.0.0.1" || cluster["host"] != "127.0.0.1" {
				t.Errorf("server %s listens on %v and its cluster on %v, not loopback", opts.ServerName, got["host"], cluster["host"])
			}
			if got["port"] != int64(14220+i) || cluster["port"] != int64(16220+i) {
				t.Errorf("server %s has port %v and cluster port %v", opts.ServerName, got["port"], cluster["port"])
			}
			if got["max_payload"] != int64(1048576) || got["system_account"] != "SYS" {
				t.Errorf("server %s has max_payload %v and system_account %v", opts.ServerName, got["max_payload"], got["system_account"])
			}
		}
	}
}

func TestRenderServerConfigRefusesOptionsAServerCannotStartWith(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*ServerConfigOptions)
	}{
		{"no server name", func(o *ServerConfigOptions) { o.ServerName = "" }},
		{"a server name with a space", func(o *ServerConfigOptions) { o.ServerName = "nats 0" }},
		{"no client port", func(o *ServerConfigOptions) { o.ClientPort = 0 }},
		{"a monitor port above 65535", func(o *ServerConfigOptions) { o.MonitorPort = 65536 }},
		{"two listeners on one port", func(o *ServerConfigOptions) { o.ProfPort = o.ClusterPort }},
		{"no store directory", func(o *ServerConfigOptions) { o.StoreDir = "" }},
		{"no route", func(o *ServerConfigOptions) { o.Routes = nil }},
		{"a route with no scheme", func(o *ServerConfigOptions) { o.Routes = []string{"127.0.0.1:16221"} }},
		{"max consumers below 0", func(o *ServerConfigOptions) { o.MaxConsumers = -1 }},
		{"an absolute auth include path", func(o *ServerConfigOptions) { o.AuthIncludePath = "/etc/nats/auth" }},
		{"both an auth include and users", func(o *ServerConfigOptions) {
			o.AuthIncludePath, o.AccountUsers = "auth", map[string][]string{"ENVOY": {"a"}}
		}},
		{"users of an account the config lacks", func(o *ServerConfigOptions) {
			o.AccountUsers = map[string][]string{"NOJS": {"control"}}
		}},
		{"one user in two accounts", func(o *ServerConfigOptions) {
			o.AccountUsers = map[string][]string{"ENVOY": {"a"}, "AUDIT": {"a"}}
		}},
		{"an empty user name", func(o *ServerConfigOptions) { o.AccountUsers = map[string][]string{"ENVOY": {""}} }},
	} {
		opts := testServerOptions(0, false)
		tc.change(&opts)
		if _, err := RenderServerConfig(natsConfTemplate, opts); err == nil {
			t.Errorf("RenderServerConfig accepted options with %s", tc.name)
		}
	}

	// A config that already has NOJS gets no second one.
	withNOJS, err := RenderServerConfig(natsConfTemplate, testServerOptions(0, true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RenderServerConfig(withNOJS, testServerOptions(0, true)); err == nil {
		t.Error("RenderServerConfig added NOJS to a config that already has it")
	}
}

func TestTheServerConfigGivesEachAccountItsUsers(t *testing.T) {
	t.Parallel()
	opts := testServerOptions(1, true)
	opts.MaxConsumers = 50
	opts.AccountUsers = map[string][]string{"ENVOY": {"listener", "dispatch"}, "AUDIT": {"auditor"}, "NOJS": {"control"}}
	rendered, err := RenderServerConfig(natsConfTemplate, opts)
	if err != nil {
		t.Fatal(err)
	}
	got, err := conf.Parse(rendered)
	if err != nil {
		t.Fatalf("the config with AccountUsers does not parse: %v\n%s", err, rendered)
	}
	accounts := testBlock(t, got, "accounts")
	for _, name := range []string{"AUDIT", "ENVOY", "NOJS", "SYS"} {
		var want any
		if users, ok := opts.AccountUsers[name]; ok {
			entries := make([]any, 0, len(users))
			for _, user := range users {
				entries = append(entries, map[string]any{"user": user})
			}
			want = entries
		}
		if users := testBlock(t, accounts, name)["users"]; !reflect.DeepEqual(users, want) {
			t.Errorf("account %s has users %v, not %v", name, users, want)
		}
	}
	if limit := testBlock(t, testBlock(t, accounts, "ENVOY"), "jetstream")["max_consumers"]; limit != int64(50) {
		t.Errorf("ENVOY's max_consumers is %v, not MaxConsumers 50", limit)
	}

	// With AuthIncludePath, each account's block includes its own file of users, which
	// nats-server reads relative to the config's directory.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "auth"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"AUDIT", "ENVOY", "NOJS", "SYS"} {
		users := fmt.Sprintf("users: [{user: %s-user}]\n", strings.ToLower(name))
		if err := os.WriteFile(filepath.Join(dir, "auth", name+".conf"), []byte(users), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	opts.AccountUsers, opts.AuthIncludePath = nil, "auth"
	rendered, err = RenderServerConfig(natsConfTemplate, opts)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "nats-1.conf")
	if err := os.WriteFile(path, []byte(rendered), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = conf.ParseFile(path)
	if err != nil {
		t.Fatalf("the config with AuthIncludePath does not parse: %v\n%s", err, rendered)
	}
	accounts = testBlock(t, got, "accounts")
	for _, name := range []string{"AUDIT", "ENVOY", "NOJS", "SYS"} {
		account := testBlock(t, accounts, name)
		want := []any{map[string]any{"user": strings.ToLower(name) + "-user"}}
		if !reflect.DeepEqual(account["users"], want) {
			t.Errorf("account %s has users %v from its include, not %v", name, account["users"], want)
		}
		if name != "AUDIT" && account["exports"] == nil {
			t.Errorf("account %s lost its exports beside its include", name)
		}
	}
}

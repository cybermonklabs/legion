package natsproof_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func goldensWithAccounts(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "infra", "core", "testdata", "authorization-*.golden"))
	require.NoError(t, err)
	texts := map[string]string{}
	for _, path := range paths {
		if text := golden(t, filepath.Base(path)); strings.Contains(text, "\naccounts {\n") {
			texts[filepath.Base(path)] = text
		}
	}
	require.GreaterOrEqual(t, len(texts), 3, "%v", paths)
	return texts
}

const newServers = "authorization-native.golden"

func requireCompared(t *testing.T, text string) {
	t.Helper()
	hub, _ := answeringHub(t, named(t, configMap, text), nil)
	_, err := compare(testwait.Context(t), hub)
	require.NoError(t, err)
}

// The hub component gives a hub without accounts a file of this package too once the hub has a login level.
func TestAccountGateCompareTakesAFileWithALoginLevelAndNoAccounts(t *testing.T) {
	t.Parallel()
	for level := range 2 {
		text := golden(t, fmt.Sprintf("authorization-login-level-%d.golden", level))
		require.NotContains(t, text, "accounts")
		requireCompared(t, text)
	}
}

func withMachine(t *testing.T, text, machine string) string {
	t.Helper()
	crossing := natsgrant.EdgeInboxPrefix(machine) + ".>"
	text = inList(t, text, "JETSTREAM", "exports", fmt.Sprintf(`{"accounts": ["CLIENTS"], "stream": %q}`, crossing))
	return inList(t, text, "CLIENTS", "imports", fmt.Sprintf(`{"stream": {"account": "JETSTREAM", "subject": %q}}`, crossing))
}

// Each file that the hub component renders with accounts is compared, also for a machine whose name has
// a dot or a backslash, which a subject holds as %2E and %5C, or another sign or letter that the
// component takes. The layout of new servers has a row for no machine.
func TestLiveAccountsOfEachRenderedFileAreCompared(t *testing.T) {
	t.Parallel()
	machines := []string{"host.example.internal", "edge:1", "edge+7", "jane's-mac", "m\u00f6we", `edge\1`}
	require.NoError(t, natslayout.CheckEdgeMachines(machines))
	require.Contains(t, natsgrant.EdgeInboxPrefix(machines[0]), "%2E")
	for name, text := range goldensWithAccounts(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text := text
			for _, machine := range machines {
				if name == newServers {
					break
				}
				text = withMachine(t, text, machine)
			}
			requireCompared(t, text)
		})
	}
}

// One more setting in a block of the file is refused by its name, whether nats-server knows it or not.
func TestLiveAccountsOfAFileWithASettingOfNoFormAreNotCompared(t *testing.T) {
	t.Parallel()
	put := func(t *testing.T, text, account, row, key string) string {
		start := strings.Index(text, "\n  "+account+" {\n")
		require.Positive(t, start, account)
		at := strings.Index(text[start:], row)
		require.Positive(t, at, "%s in %s", row, account)
		at += start + strings.Index(row, "{") + 1
		return text[:at] + key + ": 5, " + text[at:]
	}
	blocks := map[string]struct {
		account, row, says string
		known              []string
	}{
		"an account": {"JETSTREAM", "  JETSTREAM {\n", `account "JETSTREAM": `,
			[]string{"nkey", "default_permissions", "maps", "limits", "msg_trace", "trace_dest"}},
		"an export of a service": {"JETSTREAM", `{"accounts": ["CLIENTS"], "service": "`, `account "JETSTREAM": an export: `,
			[]string{"response", "threshold", "response_max_time", "response_time", "latency", "account_token_position", "allow_trace"}},
		"an export of a stream": {"JETSTREAM", `{"accounts": ["CLIENTS"], "stream": "`, `account "JETSTREAM": an export: `,
			[]string{"response", "response_type", "threshold", "response_threshold", "response_max_time", "response_time", "latency", "account_token_position", "allow_trace"}},
		"an import of a service": {"CLIENTS", `{"service": {"account": "JETSTREAM"`, `account "CLIENTS": an import: `, []string{"prefix", "share", "allow_trace"}},
		"an import of a stream":  {"CLIENTS", `{"stream": {"account": "`, `account "CLIENTS": an import: `, []string{"prefix", "share", "allow_trace"}},
		"an import's own export": {"CLIENTS", `{"account": "JETSTREAM", "subject": "`, `account "CLIENTS": an import: `, nil},
	}
	known := []string{
		"listen", "client_advertise", "port", "server_name", "host", "net", "debug", "trace", "trace_verbose", "trace_headers", "logtime", "logtime_utc",
		"maps", "disable_sublist_cache", "no_sublist_cache", "default_sentinel", "http", "https", "http_port", "monitor_port", "https_port",
		"http_base_path", "cluster", "gateway", "leaf", "store_dir", "storedir", "jetstream", "logfile", "log_file", "logfile_size_limit",
		"log_size_limit", "logfile_max_num", "log_max_num", "syslog", "remote_syslog", "pidfile", "pid_file", "ports_file_dir", "prof_port",
		"prof_block_rate", "max_control_line", "max_connect_line", "allowed_algorithms", "max_payload", "max_pending", "proxy_protocol",
		"max_connections", "max_conn", "max_traced_msg_len", "max_subscriptions", "max_subs", "max_sub_tokens", "max_subscription_tokens", "tls", "ocsp",
		"allow_non_tls", "write_deadline", "write_timeout", "lame_duck_duration", "lame_duck_grace_period", "operator", "operators", "roots", "root",
		"root_operators", "root_operator", "resolver", "account_resolver", "accounts_resolver", "resolver_tls", "resolver_preload",
		"resolver_pinned_accounts", "system_account", "system", "no_system_account", "no_system", "no_sys_acc", "no_header_support", "trusted",
		"trusted_keys", "connect_error_reports", "reconnect_error_reports", "websocket", "ws", "mqtt", "feature_flags", "default_js_domain", "ocsp_cache",
		"no_fast_producer_stall", "max_closed_clients", "proxies",
	}
	refused := func(t *testing.T, text, says string, keys []string) {
		_, forms, found := strings.Cut(refusalWithoutAReading(t, text), "the comparison takes no file with ")
		require.True(t, found)
		var want []string
		for _, key := range keys {
			want = append(want, says+key)
		}
		require.ElementsMatch(t, want, strings.Split(forms, "; "))
	}
	for file, text := range goldensWithAccounts(t) {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			refused(t, text+strings.Join(append(known, "example_setting"), ": 5\n")+": 5\n", "the top level: ", append(known, "example_setting"))
			partner := strings.NewReplacer()
			if file == newServers {
				partner = strings.NewReplacer("JETSTREAM", "SESSION")
			}
			for _, block := range blocks {
				keys := append(block.known, "example_setting")
				refused(t, put(t, text, partner.Replace(block.account), partner.Replace(block.row), strings.Join(keys, ": 5, ")), partner.Replace(block.says), keys)
			}
		})
	}
	keys := []string{"cluster", "dest", "example_setting"}
	refused(t, put(t, openText(t), "EXAMPLE_A", `{"destination": "example.project-7.left.$1"`, strings.Join(keys, ": 5, ")), `account "EXAMPLE_A": a mapping: `, keys)
}

const (
	openExport   = `{"accounts": ["EXAMPLE_B"], "service": "example.project-7.open"}`
	firstImport  = `{"service": {"account": "EXAMPLE_A", "subject": "example.project-7.one"}}`
	streamImport = `{"stream": {"account": "EXAMPLE_A", "subject": "_INBOX.example-reply.machine-9.>"}}`
	firstExport  = `{"accounts": ["EXAMPLE_B"], "service": "example.project-7.one"}`
	streamExport = `{"accounts": ["EXAMPLE_B"], "stream": "_INBOX.example-reply.machine-9.>"}`
	lastAccount  = "  EXAMPLE_C {}\n"
)

func with(row, more string) string { return strings.TrimSuffix(row, "}") + ", " + more + "}" }

func declared(name, body string) string {
	return lastAccount + fmt.Sprintf("  %q {\n%s  }\n", name, body)
}

// Every other form of a file than those that the hub component renders, and a mapping with one target or
// with weighted ones, is refused before a server reads it: nats-server could read it in more than one
// way, or not show all of it.
func TestLiveAccountsOfAFileOfAnotherFormAreNotCompared(t *testing.T) {
	t.Parallel()
	const split = `"example.split.*": [`
	const global = `mappings: {"example.project-7.global": "example.project-7.moved"}`
	type row struct{ from, to, says string }
	rows := map[string]row{
		"a jetstream with limits":    {lastAccount, "  EXAMPLE_C {\n    jetstream {\n      max_streams: 5\n    }\n  }\n", `account "EXAMPLE_C": jetstream`},
		"a jetstream that is true":   {lastAccount, "  EXAMPLE_C {\n    jetstream: true\n  }\n", `account "EXAMPLE_C": jetstream`},
		"an export for everyone":     {openExport, `{"service": "example.project-7.open"}`, `account "EXAMPLE_A": an export: no accounts`},
		"an export for nobody":       {openExport, `{"accounts": [], "service": "example.project-7.open"}`, `account "EXAMPLE_A": an export: no accounts`},
		"an export in pieces":        {openExport, with(openExport, `"response_type": "chunked"`), `account "EXAMPLE_A": an export: response_type`},
		"a threshold that is a list": {openExport, with(openExport, `"response_threshold": ["1m"]`), `account "EXAMPLE_A": an export: response_threshold`},
		"one export twice":           {openExport, openExport + "\n" + strings.Replace(openExport, "EXAMPLE_B", "EXAMPLE_C", 1), `account "EXAMPLE_A": an export: one subject twice`},
		"one import twice":           {firstImport, firstImport + "\n" + firstImport, `account "EXAMPLE_B": an import: one row twice`},
		"a share that is a number":   {firstImport, with(firstImport, `"share": 1`), `account "EXAMPLE_B": an import: share`},
		"a share of a stream":        {streamImport, with(streamImport, `"share": true`), `account "EXAMPLE_B": an import: share`},
		"an import under a prefix":   {streamImport, with(streamImport, `"prefix": "example.local"`), `account "EXAMPLE_B": an import: prefix`},
		"a to with a wildcard":       {streamImport, with(streamImport, `"to": "example.local.>"`), `account "EXAMPLE_B": an import: a to of another form`},
		"a to of a pattern":          {streamImport, with(streamImport, `"to": "example.local"`), `account "EXAMPLE_B": an import: a to of another form`},
		"a to with a placeholder":    {firstImport, with(firstImport, `"to": "example.$1"`), `account "EXAMPLE_B": an import: a to of another form`},
		"a to that is a number":      {firstImport, with(firstImport, `"to": 5`), `account "EXAMPLE_B": an import: a to of another form`},
		"an import of no export":     {firstImport, strings.Replace(firstImport, ".one", ".none", 1), `account "EXAMPLE_B": an import: no export of exactly its subject`},
		"an import of another kind":  {firstImport, strings.Replace(firstImport, "service", "stream", 1), `account "EXAMPLE_B": an import: no export of exactly its subject`},
		"an import of a wider export": {firstExport, strings.Replace(firstExport, "one", "*", 1),
			`account "EXAMPLE_B": an import: no export of exactly its subject`},
		"an import of two exports": {firstExport, strings.Replace(firstExport, "project-7", "*", 1) + "\n" + strings.Replace(firstExport, "one", "*", 1),
			`account "EXAMPLE_B": an import: no export of exactly its subject`},
		"a stream of two exports": {streamExport, strings.Replace(streamExport, "machine-9.", "", 1) + "\n" + strings.Replace(streamExport, "example-reply", "*", 1),
			`account "EXAMPLE_B": an import: no export of exactly its subject`},
		"an import of an export of nats-server": {lastAccount, declared("EXAMPLE_D", "    imports: [\n      {\"service\": {\"account\": \"$SYS\", \"subject\": \"$SYS.REQ.ACCOUNT.EXAMPLE_D.CONNZ\"}}\n    ]\n"),
			`account "EXAMPLE_D": an import: no export of exactly its subject`},
		"an import of one that nats-server adds later": {lastAccount, declared("EXAMPLE_D", "    imports: [\n      {\"service\": {\"account\": \"$SYS\", \"subject\": \"$JS.API.>\"}}\n    ]\n") +
			"  \"$SYS\" {\n    exports: [\n      {\"accounts\": [\"EXAMPLE_D\"], \"service\": \"$JS.API.>\"}\n    ]\n  }\n", `account "$SYS": exports`},
		"JetStream of the system account": {lastAccount, declared("$SYS", "    jetstream: enabled\n"), `account "$SYS": jetstream`},
		"mappings of the system account":  {lastAccount, declared("$SYS", "    mappings: {\"example.none\": \"example.new\"}\n"), `account "$SYS": mappings`},
		"imports of the system account": {lastAccount, declared("$SYS", "    imports: [\n      "+strings.Replace(firstImport, ".one", ".two", 1)+"\n    ]\n"),
			`account "$SYS": imports`},
		"a limit of the system account":   {lastAccount, declared("$SYS", "    limits {\n      max_connections: 1\n    }\n"), `account "$SYS": limits`},
		"a placeholder in an export":      {openExport, openExport + "\n" + `{"accounts": ["EXAMPLE_B"], "service": "example.{{account-hash()}}"}`, `account "EXAMPLE_A": an export: a subject of another form`},
		"a placeholder in an import":      {firstImport, firstImport + "\n" + `{"service": {"account": "EXAMPLE_A", "subject": "example.$1"}}`, `account "EXAMPLE_B": an import: a subject of another form`},
		"a placeholder before a mapping":  {split, `"example.{{account-hash()}}.*": "example.new", ` + split, `account "EXAMPLE_A": a mapping: a source of another form`},
		"a function in a mapping":         {`"example.project-7.new"`, `"example.{{wildcard(1)}}"`, `account "EXAMPLE_A": a mapping: a target of another form`},
		"a function in a list of targets": {`"destination": "example.project-7.left.$1"`, `"destination": "example.{{wildcard(1)}}"`, `account "EXAMPLE_A": a mapping: a target of another form`},
		"a mapping to nothing":            {split, `"example.none": "", ` + split, `account "EXAMPLE_A": a mapping: a target of another form`},
		"a mapping to an empty list":      {split, `"example.none": [], ` + split, `account "EXAMPLE_A": a mapping: no target`},
		"a weight that is a text":         {`"weight": 30`, `"weight": "30%"`, `account "EXAMPLE_A": a mapping: weight`},
		"a target without a weight":       {`, "weight": 30`, ``, `account "EXAMPLE_A": a mapping: weight`},
		"two mappings that overlap":       {split, `"example.split.one": "example.new", ` + split, `account "EXAMPLE_A": two mappings that overlap`},
		"a global mapping to nothing":     {global, strings.Replace(global, "{", `{"example.none": "", `, 1), "the top level: a mapping: a target of another form"},
		"two global mappings":             {global, strings.Replace(global, "{", `{"example.>": "example.new.>", `, 1), "the top level: two mappings that overlap"},
		"the global account beside them":  {lastAccount, declared("$G", ""), `the top level: mappings beside an account "$G"`},
		"an export to no account of the file": {openExport, strings.Replace(openExport, `"EXAMPLE_B"`, `"EXAMPLE_B", "EXAMPLE_Z"`, 1),
			`account "EXAMPLE_A": an export: an account that the file does not declare`},
		"an export to the global account that the file lacks": {openExport, strings.Replace(openExport, `"EXAMPLE_B"`, `"EXAMPLE_B", "$G"`, 1),
			`account "EXAMPLE_A": an export: an account that the file does not declare`},
		"a word that is a hub's variable": {openExport, openExport + "\n" + `{"accounts": ["EXAMPLE_B"], "service": "example.$sys"}`, `account "EXAMPLE_A": an export: a subject of another form`},
	}
	escaped := strings.NewReplacer(`"`, `\"`, `\`, `\\`)
	for name, subject := range map[string]string{
		"an empty word": "example..one", "no first word": ".example", "no last word": "example.", "more after the tail": "example.>.one", "a star in a word": "example.o*e",
		"half an escape": "example.50%", "a gap": "example one", "a dollar in a word": "example.o$e", "a brace": "example.o{e", "a closing brace": "example.o}e",
		"a quotation mark": `example.o"e`, "a backslash": `example.o\e`, "a control character": "example.o\u0085e", "a letter that nobody sees": "example.o\u200be",
		"bytes that are no text": "example.o\xffe", "the character that a server shows for such bytes": "example.o\ufffde", "a space that is not ASCII": "example.o\u00a0e",
	} {
		rows["a subject with "+name] = row{openExport, openExport + "\n" + fmt.Sprintf(`{"accounts": ["EXAMPLE_B"], "service": "%s"}`, escaped.Replace(subject)), `account "EXAMPLE_A": an export: a subject of another form`}
	}
	for name, account := range map[string]string{
		"outside": "../example", "below": "example/one", "of one dot": ".", "of two dots": "..", "with a dollar": "$EXAMPLE", "of two words": "example.one",
	} {
		rows["an account "+name] = row{lastAccount, declared(account, "    jetstream: enabled\n"), fmt.Sprintf("account %q: its name", account)}
	}
	for name, row := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Contains(t, refusalWithoutAReading(t, replacedOnce(t, openText(t), row.from, row.to)), row.says)
		})
	}
	t.Run("the row of one machine twice", func(t *testing.T) {
		t.Parallel()
		refused := refusalWithoutAReading(t, withMachine(t, withMachine(t, openText(t), "machine-8"), "machine-8"))
		require.Contains(t, refused, `account "JETSTREAM": an export: one subject twice`)
		require.Contains(t, refused, `account "CLIENTS": an import: one row twice`)
	})
}

// Every other form that the comparison takes, beside those of the rendered files, is compared.
func TestLiveAccountsOfAFileOfATakenFormAreCompared(t *testing.T) {
	t.Parallel()
	_, user := testnats.User(t)
	for name, row := range map[string]struct{ from, to string }{
		"how long an answer may take":   {openExport, with(openExport, `"response_type": "singleton", "response_threshold": "1m"`)},
		"the link's listener":           {"authorization {\n", "leafnodes {\n  port: -1\n}\nauthorization {\n"},
		"a wider export beside its own": {firstExport, firstExport + "\n" + strings.Replace(firstExport, "one", "*", 1) + "\n" + strings.Replace(firstExport, "project-7", "*", 1)},
		"an import under another name":  {firstImport, with(firstImport, `"to": "$JS.example.API.CONSUMER.INFO"`)},
		"an import that says who asks":  {firstImport, with(firstImport, `"share": true`)},
		"one import under two names":    {firstImport, firstImport + "\n" + with(firstImport, `"to": "example.local.one"`) + "\n" + with(firstImport, `"to": "example.local.two"`)},
		"an account's users":            {lastAccount, "  EXAMPLE_C {\n    users: [\n      {\"nkey\": \"" + user + "\"}\n    ]\n  }\n"},
		"users of the system account":   {lastAccount, declared("$SYS", "    users: [\n      {\"nkey\": \""+user+"\"}\n    ]\n")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireCompared(t, replacedOnce(t, openText(t), row.from, row.to))
		})
	}
}

// The refusal names each form once, in the order of the accounts.
func TestLiveAccountsRefuseEveryFormAtOnce(t *testing.T) {
	t.Parallel()
	text := replacedOnce(t, openText(t), "  EXAMPLE_C {}\n", "  EXAMPLE_C {\n    limits {\n      max_connections: 5\n    }\n  }\n")
	refused := refusalWithoutAReading(t, strings.ReplaceAll(text, `{"accounts": ["EXAMPLE_B"], `, "{")+"max_payload: 1024\n")
	_, forms, found := strings.Cut(refused, "the comparison takes no file with ")
	require.True(t, found, refused)
	names := strings.Split(forms, "; ")
	require.Equal(t, []string{"the top level: max_payload", `account "EXAMPLE_A": an export: no accounts`, `account "EXAMPLE_C": limits`}, names)
}

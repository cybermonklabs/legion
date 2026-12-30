package natsproof_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsproof"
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

func requireCompared(t *testing.T, text string) {
	t.Helper()
	hub, _ := answeringHub(t, named(t, configMap, text), nil)
	_, err := natsproof.Compare(testwait.Context(t), hub)
	require.NoError(t, err)
}

// Each file that the hub component renders with accounts is compared, also for a machine whose name has
// a dot, which a subject holds as %2E.
func TestLiveAccountsOfEachRenderedFileAreCompared(t *testing.T) {
	t.Parallel()
	machine := natsgrant.EdgeInboxPrefix("host.example.internal") + ".>"
	require.Contains(t, machine, "%2E")
	for name, text := range goldensWithAccounts(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text := inList(t, text, "JETSTREAM", "exports", fmt.Sprintf(`{"accounts": ["CLIENTS"], "stream": %q}`, machine))
			requireCompared(t, inList(t, text, "CLIENTS", "imports", fmt.Sprintf(`{"stream": {"account": "JETSTREAM", "subject": %q}}`, machine)))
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
		"an import of a service": {"CLIENTS", `{"service": {"account": "`, `account "CLIENTS": an import: `, []string{"prefix", "share", "allow_trace"}},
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
	for file, text := range goldensWithAccounts(t) {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			for _, key := range append(known, "example_setting") {
				require.Contains(t, refusalWithoutAReading(t, text+key+": 5\n"), "the top level: "+key)
			}
			for name, block := range blocks {
				for _, key := range append(block.known, "example_setting") {
					require.Contains(t, refusalWithoutAReading(t, put(t, text, block.account, block.row, key)), block.says+key, name)
				}
			}
		})
	}
	for _, key := range []string{"cluster", "dest", "example_setting"} {
		text := put(t, openText(t), "EXAMPLE_A", `{"destination": "example.project-7.left.$1"`, key)
		require.Contains(t, refusalWithoutAReading(t, text), `account "EXAMPLE_A": a mapping: `+key)
	}
}

// Every other form of a file than those that the hub component renders, and a mapping with one target or
// with weighted ones, is refused before a server reads it: nats-server could read it in more than one
// way, or not show all of it.
func TestLiveAccountsOfAFileOfAnotherFormAreNotCompared(t *testing.T) {
	t.Parallel()
	const openExport = `{"accounts": ["EXAMPLE_B"], "service": "example.project-7.open"}`
	const firstImport = `{"service": {"account": "EXAMPLE_A", "subject": "example.project-7.one"}}`
	const streamImport = `{"stream": {"account": "EXAMPLE_A", "subject": "_INBOX.example-reply.machine-9.>"}}`
	const firstExport = `{"accounts": ["EXAMPLE_B"], "service": "example.project-7.one"}`
	const streamExport = `{"accounts": ["EXAMPLE_B"], "stream": "_INBOX.example-reply.machine-9.>"}`
	const split = `"example.split.*": [`
	const lastAccount = "  EXAMPLE_C {}\n"
	const global = `mappings: {"example.project-7.global": "example.project-7.moved"}`
	with := func(row, more string) string { return strings.TrimSuffix(row, "}") + ", " + more + "}" }
	declared := func(name, body string) string { return lastAccount + fmt.Sprintf("  %q {\n%s  }\n", name, body) }
	machine := natsgrant.EdgeInboxPrefix("machine-8") + ".>"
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
		"a limit of the system account":   {lastAccount, declared("$SYS", "    limits {\n      max_connections: 1\n    }\n"), `account "$SYS": limits`},
		"a placeholder in an export":      {openExport, openExport + "\n" + `{"accounts": ["EXAMPLE_B"], "service": "example.{{account-hash()}}"}`, `account "EXAMPLE_A": an export: a subject of another form`},
		"a placeholder in an import":      {firstImport, firstImport + "\n" + `{"service": {"account": "EXAMPLE_A", "subject": "example.$1"}}`, `account "EXAMPLE_B": an import: a subject of another form`},
		"a placeholder before a mapping":  {split, `"example.{{account-hash()}}.*": "example.new", ` + split, `account "EXAMPLE_A": a mapping: a source of another form`},
		"a function in a mapping":         {`"example.project-7.new"`, `"example.{{wildcard(1)}}"`, `account "EXAMPLE_A": a mapping: a target of another form`},
		"a mapping to nothing":            {split, `"example.none": "", ` + split, `account "EXAMPLE_A": a mapping: a target of another form`},
		"a mapping to an empty list":      {split, `"example.none": [], ` + split, `account "EXAMPLE_A": a mapping: no target`},
		"a weight that is a text":         {`"weight": 30`, `"weight": "30%"`, `account "EXAMPLE_A": a mapping: weight`},
		"a target without a weight":       {`, "weight": 30`, ``, `account "EXAMPLE_A": a mapping: weight`},
		"two mappings that overlap":       {split, `"example.split.one": "example.new", ` + split, `account "EXAMPLE_A": two mappings that overlap`},
		"a global mapping to nothing":     {global, strings.Replace(global, "{", `{"example.none": "", `, 1), "the top level: a mapping: a target of another form"},
		"two global mappings":             {global, strings.Replace(global, "{", `{"example.>": "example.new.>", `, 1), "the top level: two mappings that overlap"},
		"the global account beside them":  {lastAccount, declared("$G", ""), `the top level: mappings beside an account "$G"`},
		"an export to a name of no form":  {openExport, strings.Replace(openExport, "EXAMPLE_B", "../example", 1), `account "EXAMPLE_A": an export: the name of an account`},
		"a word that is a hub's variable": {openExport, openExport + "\n" + `{"accounts": ["EXAMPLE_B"], "service": "example.$sys"}`, `account "EXAMPLE_A": an export: a subject of another form`},
	}
	for name, subject := range map[string]string{
		"an empty word": "example..one", "no first word": ".example", "no last word": "example.", "more after the tail": "example.>.one", "a star in a word": "example.o*e",
		"half an escape": "example.50%", "a gap": "example one", "another letter": "example.é",
	} {
		rows["a subject with "+name] = row{openExport, openExport + "\n" + fmt.Sprintf(`{"accounts": ["EXAMPLE_B"], "service": %q}`, subject), `account "EXAMPLE_A": an export: a subject of another form`}
	}
	for name, account := range map[string]string{
		"outside": "../../example", "below": "example/one", "of one dot": ".", "of two dots": "..", "with a dollar": "$EXAMPLE", "of two words": "example.one",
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
		text := openText(t)
		for range 2 {
			text = inList(t, text, "JETSTREAM", "exports", fmt.Sprintf(`{"accounts": ["CLIENTS"], "stream": %q}`, machine))
			text = inList(t, text, "CLIENTS", "imports", fmt.Sprintf(`{"stream": {"account": "JETSTREAM", "subject": %q}}`, machine))
		}
		refused := refusalWithoutAReading(t, text)
		require.Contains(t, refused, `account "JETSTREAM": an export: one subject twice`)
		require.Contains(t, refused, `account "CLIENTS": an import: one row twice`)
	})
	_, user := testnats.User(t)
	for name, row := range map[string]struct{ from, to string }{
		"how long an answer may take":   {openExport, with(openExport, `"response_type": "singleton", "response_threshold": "1m"`)},
		"the link's listener":           {"authorization {\n", "leafnodes {\n  port: -1\n}\nauthorization {\n"},
		"a wider export beside its own": {firstExport, firstExport + "\n" + strings.Replace(firstExport, "one", "*", 1) + "\n" + strings.Replace(firstExport, "project-7", "*", 1)},
		"an import under another name":  {firstImport, with(firstImport, `"to": "$JS.example.API.CONSUMER.INFO"`)},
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

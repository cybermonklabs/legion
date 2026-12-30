package natsproof_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

type answers func(reading int, servers []natscensus.ServerAccounts)

func answeringHub(t *testing.T, file []byte, change answers) (natsproof.Hub, *int) {
	t.Helper()
	entry, err := natslayout.FileEntryOf(file)
	require.NoError(t, err)
	return hubNaming(t, file, entry, change)
}

func hubNaming(t *testing.T, file []byte, entry string, change answers) (natsproof.Hub, *int) {
	t.Helper()
	accounts, err := natsproof.Loaded(file)
	require.NoError(t, err)
	readings := 0
	return natsproof.WithoutPause(natsproof.Hub{
		Servers: []string{"n1", "n2", "n3"},
		File:    func(context.Context) ([]byte, error) { return file, nil },
		Read: func(context.Context) ([]natscensus.ServerAccounts, error) {
			readings++
			var servers []natscensus.ServerAccounts
			for _, name := range []string{"n1", "n2", "n3"} {
				identity := natscensus.ServerIdentity{ID: "ID-" + name, Version: "1.2.3", Metadata: map[string]string{natslayout.FileEntryKey: entry}}
				servers = append(servers, natscensus.ServerAccounts{Name: name, Before: identity, After: identity, Accounts: maps.Clone(accounts)})
			}
			if change != nil {
				change(readings, servers)
			}
			return servers, nil
		},
		Proofs: &proofs{data: map[string]string{natsproof.LayoutKey: "an old proof", "other": "kept"}},
	}), &readings
}

func refusal(t *testing.T, ctx context.Context, hub natsproof.Hub, differs bool) string {
	t.Helper()
	digest, err := natsproof.Prove(ctx, hub)
	return hub.Proofs.(*proofs).requireNone(t, digest, err, differs)
}

func refusalWithoutAReading(t *testing.T, text string) string {
	t.Helper()
	ctx, end := context.WithCancel(testwait.Context(t))
	defer end()
	readings := 0
	refused := refusal(t, ctx, natsproof.WithoutPause(natsproof.Hub{
		Servers: []string{"n1", "n2", "n3"},
		File:    func(context.Context) ([]byte, error) { return named(t, configMap, text), nil },
		Read: func(context.Context) ([]natscensus.ServerAccounts, error) {
			readings++
			end()
			return nil, ctx.Err()
		},
		Proofs: &proofs{data: map[string]string{natsproof.LayoutKey: "an old proof", "other": "kept"}},
	}), false)
	require.Zero(t, readings, refused)
	return refused
}

func openFile(t *testing.T) []byte {
	t.Helper()
	return named(t, configMap, openText(t))
}

func changedOnce(t *testing.T, raw json.RawMessage, from, to string) json.RawMessage {
	t.Helper()
	return json.RawMessage(replacedOnce(t, string(raw), from, to))
}

// A server that reloads has none of an account's entries for a moment. So accounts that differ are read
// again before they count. Where the caller's time ends before that, nothing is said to differ.
func TestLiveAccountsThatDifferAreReadOnceMore(t *testing.T) {
	t.Parallel()
	file := openFile(t)
	emptied := func(last int) answers {
		return func(reading int, servers []natscensus.ServerAccounts) {
			if reading <= last {
				delete(servers[2].Accounts, "EXAMPLE_A")
			}
		}
	}
	hub, readings := answeringHub(t, file, emptied(1))
	_, err := natsproof.Compare(testwait.Context(t), hub)
	require.NoError(t, err)
	require.Equal(t, 2, *readings)

	hub, readings = answeringHub(t, file, emptied(2))
	refusal(t, testwait.Context(t), hub, true)
	require.Equal(t, 2, *readings)

	ctx, end := context.WithCancel(testwait.Context(t))
	hub, readings = answeringHub(t, file, func(reading int, servers []natscensus.ServerAccounts) {
		emptied(1)(reading, servers)
		end()
	})
	err = errors.New(refusal(t, ctx, hub, false))
	require.ErrorContains(t, err, `no second reading shows again that "n3" (nats-server 1.2.3) lacks the account "EXAMPLE_A"`)
	require.Equal(t, 1, *readings)
}

type reading func(servers []natscensus.ServerAccounts) error

func together(readings ...reading) reading {
	return func(servers []natscensus.ServerAccounts) error {
		errs := make([]error, len(readings))
		for i, one := range readings {
			errs[i] = one(servers)
		}
		return errors.Join(errs...)
	}
}

// A difference counts where two complete readings, one after the other, show it on the same server, in
// the same account and of the same kind, whatever else either of them shows. A reading in between that
// is not complete shows nothing. While one difference has been shown once alone, the hub is read again,
// and where the caller's time ends before, that one is named apart. What counts stays named beside
// whatever ends the readings, until a complete one does not show it.
func TestLiveAccountsDifferWhereTwoReadingsShowTheSame(t *testing.T) {
	t.Parallel()
	file := openFile(t)
	lacks := func(server int, account string) reading {
		return func(servers []natscensus.ServerAccounts) error {
			delete(servers[server].Accounts, account)
			return nil
		}
	}
	edits := func(server int, from, to string) reading {
		return func(servers []natscensus.ServerAccounts) error {
			servers[server].Accounts["EXAMPLE_A"] = changedOnce(t, servers[server].Accounts["EXAMPLE_A"], from, to)
			return nil
		}
	}
	right := together()
	export := edits(2, `"subject":"example.project-7.open"`, `"subject":"example.project-7.closed"`)
	jetStream := edits(2, `"jetstream_enabled":false`, `"jetstream_enabled":true`)
	unknown := edits(1, `"account_name":"EXAMPLE_A"`, `"account_name":"EXAMPLE_A","example_field":1`)
	silent := func(servers []natscensus.ServerAccounts) error {
		servers[0].Before.ID, servers[0].After.ID = "", ""
		return nil
	}
	failed := func([]natscensus.ServerAccounts) error { return natscensus.ErrServerSilent }
	anotherRelease := func(servers []natscensus.ServerAccounts) error {
		servers[0].Before.Version, servers[0].After.Version = "1.2.4", "1.2.4"
		return nil
	}
	const lacksExport = `"n3" (nats-server 1.2.3) in the account "EXAMPLE_A" lacks 1 service export of the file, has 1 that the file does not have`
	for name, row := range map[string]struct {
		readings []reading
		says     string
		ends     bool
	}{
		"on two servers":                {[]reading{lacks(0, "EXAMPLE_A"), lacks(1, "EXAMPLE_A"), right}, "", false},
		"in two accounts":               {[]reading{lacks(2, "EXAMPLE_A"), lacks(2, "EXAMPLE_B"), right}, "", false},
		"of two kinds":                  {[]reading{export, jetStream, right}, "", false},
		"by turns":                      {[]reading{export, jetStream, export, jetStream, right}, "", false},
		"around a silent server":        {[]reading{export, silent, export}, lacksExport, false},
		"around an error of the reader": {[]reading{export, failed, export}, lacksExport, false},
		"on a server of two releases":   {[]reading{lacks(0, "EXAMPLE_A"), together(lacks(0, "EXAMPLE_A"), anotherRelease)}, `: "n1" (nats-server 1.2.4) lacks the account "EXAMPLE_A"`, false},
		"beside one of one moment":      {[]reading{export, together(export, lacks(1, "EXAMPLE_B")), export}, lacksExport, false},
		"beside one at the end": {[]reading{export, together(export, lacks(1, "EXAMPLE_B"))},
			lacksExport + `; and could not compare: no second reading shows again that "n2" (nats-server 1.2.3) lacks the account "EXAMPLE_B"`, true},
		"no longer in the last one": {[]reading{export, together(export, lacks(1, "EXAMPLE_B")), right}, "", false},
		"before a silent server at the end": {[]reading{export, together(export, lacks(1, "EXAMPLE_B")), silent},
			lacksExport + `; and could not compare: "n1" gave no id; no second reading shows again that "n2" (nats-server 1.2.3) lacks the account "EXAMPLE_B"`, true},
		"before an error of the reader at the end": {[]reading{export, together(export, lacks(1, "EXAMPLE_B")), failed, failed},
			lacksExport + "; and could not compare: read the servers' accounts: " + natscensus.ErrServerSilent.Error() + "; no second reading shows again", true},
		"beside an unknown field": {[]reading{together(lacks(0, "EXAMPLE_A"), unknown), together(lacks(0, "EXAMPLE_A"), unknown)},
			`"n1" (nats-server 1.2.3) lacks the account "EXAMPLE_A"; and could not compare: "n2" (nats-server 1.2.3) account "EXAMPLE_A": its answer holds the field`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, end := context.WithCancel(testwait.Context(t))
			defer end()
			hub, readings := answeringHub(t, file, nil)
			read := hub.Read
			hub.Read = func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
				servers, err := read(ctx)
				if *readings <= len(row.readings) {
					err = row.readings[*readings-1](servers)
				}
				if row.ends && *readings == len(row.readings) {
					end()
				}
				return servers, err
			}
			_, err := natsproof.Compare(ctx, hub)
			require.Equal(t, len(row.readings), *readings, "%v", err)
			if row.says == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, natsproof.ErrDiffers)
			require.ErrorContains(t, err, row.says)
		})
	}
}

// The entries that a server adds to an account by itself are no difference in their own form, and one
// in any other.
func TestLiveAccountsHoldTheEntriesOfTheServerItselfInTheirExactForm(t *testing.T) {
	t.Parallel()
	file := openFile(t)
	const own = `"subject":"$SYS.REQ.USER.EXAMPLE_C.INFO"`
	hub, _ := answeringHub(t, file, func(_ int, servers []natscensus.ServerAccounts) {
		require.Contains(t, string(servers[2].Accounts["EXAMPLE_C"]), own)
	})
	_, err := natsproof.Compare(testwait.Context(t), hub)
	require.NoError(t, err)

	hub, _ = answeringHub(t, file, func(_ int, servers []natscensus.ServerAccounts) {
		raw := string(servers[2].Accounts["EXAMPLE_C"])
		at := strings.Index(raw, own)
		shared := strings.Index(raw[at:], `"share":true`)
		require.Positive(t, shared)
		servers[2].Accounts["EXAMPLE_C"] = json.RawMessage(raw[:at+shared] + `"share":false` + raw[at+shared+len(`"share":true`):])
	})
	_, err = natsproof.Compare(testwait.Context(t), hub)
	require.ErrorIs(t, err, natsproof.ErrDiffers)
	require.ErrorContains(t, err, `"n3" (nats-server 1.2.3) in the account "EXAMPLE_C" lacks 1 service import of the file, has 1`)
}

// The form of an answer says nothing: a reader of the monitoring port gets it with line breaks. Nor does
// the count of the leaf nodes, which a hub with a link to another one has.
func TestLiveAccountsAreComparedByTheirValues(t *testing.T) {
	t.Parallel()
	hub, _ := answeringHub(t, openFile(t), func(_ int, servers []natscensus.ServerAccounts) {
		for name, raw := range servers[1].Accounts {
			var indented bytes.Buffer
			require.NoError(t, json.Indent(&indented, raw, "", "  "))
			servers[1].Accounts[name] = indented.Bytes()
			servers[2].Accounts[name] = changedOnce(t, servers[2].Accounts[name], `"leafnode_connections":0`, `"leafnode_connections":2`)
		}
	})
	_, err := natsproof.Compare(testwait.Context(t), hub)
	require.NoError(t, err)
}

// An answer about another account, or with a field that this release does not know, is not compared, and
// is not read again.
func TestLiveAccountsWithAnUnknownFieldAreNotCompared(t *testing.T) {
	t.Parallel()
	for name, field := range map[string]struct{ from, to string }{
		"in the account":  {`"account_name":"EXAMPLE_A"`, `"account_name":"EXAMPLE_A","example_field":"project-7"`},
		"of another name": {`"account_name":"EXAMPLE_A"`, `"account_name":"EXAMPLE_C"`},
		"in a crossing":   {`"subject":"example.project-7.open"`, `"subject":"example.project-7.open","example_field":1`},
		"of another type": {`"jetstream_enabled":false`, `"jetstream_enabled":"project-7"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub, readings := answeringHub(t, openFile(t), func(_ int, servers []natscensus.ServerAccounts) {
				servers[2].Accounts["EXAMPLE_A"] = changedOnce(t, servers[2].Accounts["EXAMPLE_A"], field.from, field.to)
			})
			err := refusal(t, testwait.Context(t), hub, false)
			require.Contains(t, err, `"n3"`)
			require.Contains(t, err, `account "EXAMPLE_A"`)
			require.Contains(t, err, "another run does not help")
			require.Equal(t, 1, *readings)
		})
	}
}

// A setting of the file that no server's answer shows is not passed over, but for the few that the
// documents name.
func TestLiveAccountsOfAFileWithASettingThatNoServerShowsAreNotCompared(t *testing.T) {
	t.Parallel()
	const openExport = `{"service": "example.project-7.open"}`
	const firstImport = `{"service": {"account": "EXAMPLE_A", "subject": "example.project-7.one"}}`
	const streamImport = `{"stream": {"account": "EXAMPLE_A", "subject": "_INBOX.example-reply.machine-9.>"}}`
	const firstExport = `{"accounts": ["EXAMPLE_B"], "service": "example.project-7.one"}`
	const streamExport = `{"accounts": ["EXAMPLE_B"], "stream": "_INBOX.example-reply.machine-9.>"}`
	for name, row := range map[string]struct{ from, to, hidden string }{
		"a limit":                       {"  EXAMPLE_C {}\n", "  EXAMPLE_C {\n    limits {\n      max_connections: 5\n    }\n  }\n", `account "EXAMPLE_C": limits`},
		"the place of an account token": {openExport, `{"service": "example.*.open", "account_token_position": 2}`, `account "EXAMPLE_A": an export: account_token_position`},
		"a latency sample":              {openExport, `{"service": "example.project-7.open", "latency": "example.latency"}`, `account "EXAMPLE_A": an export: latency`},
		"a shared import":               {firstImport, strings.TrimSuffix(firstImport, "}") + `, "share": true}`, `account "EXAMPLE_B": an import: share`},
		"a prefix of a service import":  {firstImport, strings.TrimSuffix(firstImport, "}") + `, "prefix": "example"}`, `account "EXAMPLE_B": an import: prefix`},
		"a placeholder in a mapping":    {`"example.split.*": `, `"example.{{account-hash()}}.*": "example.new", "example.split.*": `, `account "EXAMPLE_A": a mapping: a subject with a placeholder`},
		"a placeholder in a to":         {firstImport, strings.TrimSuffix(firstImport, "}") + `, "to": "example.$2.$1"}`, `account "EXAMPLE_B": an import: a subject with a placeholder`},
		"a placeholder in a prefix":     {streamImport, strings.TrimSuffix(streamImport, "}") + `, "prefix": "example.{{wildcard(1)}}"}`, `account "EXAMPLE_B": an import: a subject with a placeholder`},
		"a to beside a prefix":          {streamImport, strings.TrimSuffix(streamImport, "}") + `, "prefix": "example", "to": "example.>"}`, `account "EXAMPLE_B": an import: to beside prefix`},
		"a placeholder in an import":    {firstImport, firstImport + "\n" + `{"service": {"account": "EXAMPLE_A", "subject": "example.{{account-hash()}}"}}`, `account "EXAMPLE_B": an import: a subject with a placeholder`},
		"a placeholder in an export":    {openExport, openExport + "\n" + `{"service": "example.{{account-hash()}}"}`, `account "EXAMPLE_A": an export: a subject with a placeholder`},
		"two exports for a service":     {firstExport, strings.Replace(firstExport, "project-7", "*", 1) + "\n" + strings.Replace(firstExport, "one", "*", 1), `account "EXAMPLE_B": an import: which of the exports`},
		"an export beside one of nats-server": {"  EXAMPLE_C {}\n", "  EXAMPLE_C {\n    imports: [\n      {\"service\": {\"account\": \"$SYS\", \"subject\": \"$SYS.REQ.ACCOUNT.EXAMPLE_C.CONNZ\"}}\n    ]\n  }\n" +
			"  \"$SYS\" {\n    exports: [\n      {\"service\": \"$SYS.REQ.ACCOUNT.EXAMPLE_C.*\"}\n    ]\n  }\n", `account "EXAMPLE_C": an import: which of the exports`},
		"two exports for a stream":    {streamExport, strings.Replace(streamExport, "machine-9.", "", 1) + "\n" + strings.Replace(streamExport, "example-reply", "*", 1), `account "EXAMPLE_B": an import: which of the exports`},
		"a mapping to nothing":        {`"example.split.*": `, `"example.none": "", "example.split.*": `, `account "EXAMPLE_A": a mapping: an empty destination`},
		"a global mapping to nothing": {`mappings: {"example.project-7.global": `, `mappings: {"example.none": "", "example.project-7.global": `, "the top level: a mapping: an empty destination"},
		"a setting of no server":      {"  EXAMPLE_C {}\n", "  EXAMPLE_C {\n    example_setting: 5\n  }\n", `account "EXAMPLE_C": example_setting`},
		"two mappings that overlap":   {`"example.split.*": `, `"example.split.one": "example.new", "example.split.*": `, `account "EXAMPLE_A": the order of two mappings that overlap`},
		"two of the global account":   {`mappings: {"example.project-7.global": `, `mappings: {"example.>": "example.new.>", "example.project-7.global": `, `the top level: the order of two mappings that overlap`},
		"a traced import":             {streamImport, strings.TrimSuffix(streamImport, "}") + `, "allow_trace": true}`, `account "EXAMPLE_B": an import: allow_trace`},
		"a traced export":             {openExport, `{"service": "example.project-7.open", "allow_trace": true}`, `account "EXAMPLE_A": an export: allow_trace`},
		"a JetStream limit":           {"  EXAMPLE_C {}\n", "  EXAMPLE_C {\n    jetstream {\n      max_streams: 5\n    }\n  }\n", `account "EXAMPLE_C": a jetstream`},
		"an option of the server":     {"  timeout: 2\n}\n", "  timeout: 2\n}\nmax_payload: 1024\n", "the top level: max_payload"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Contains(t, refusalWithoutAReading(t, replacedOnce(t, openText(t), row.from, row.to)), row.hidden)
		})
	}
	_, user := testnats.User(t)
	for name, row := range map[string]struct{ from, to string }{
		"how long an answer may take":   {openExport, `{"service": "example.project-7.open", "response_type": "singleton", "response_threshold": "1m"}`},
		"the link's listener":           {"authorization {\n", "leafnodes {\n  port: -1\n}\nauthorization {\n"},
		"a wider export beside its own": {firstExport, firstExport + "\n" + strings.Replace(firstExport, "one", "*", 1) + "\n" + strings.Replace(firstExport, "project-7", "*", 1)},
		"an import to a subject":        {streamImport, strings.TrimSuffix(streamImport, "}") + `, "to": "example.local.>"}`},
		"an import under a prefix":      {streamImport, strings.TrimSuffix(streamImport, "}") + `, "prefix": "example.local"}`},
		"an account's users":            {"  EXAMPLE_C {}\n", "  EXAMPLE_C {\n    users: [\n      {\"nkey\": \"" + user + "\"}\n    ]\n  }\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub, _ := answeringHub(t, named(t, configMap, replacedOnce(t, openText(t), row.from, row.to)), nil)
			_, err := natsproof.Compare(testwait.Context(t), hub)
			require.NoError(t, err)
		})
	}
}

// nats-server keeps the store of an account in a directory of the account's name. A name that leads out
// of the directory for temporary files is refused before a server reads the file.
func TestLiveAccountsOfAnAccountThatNamesAPathAreNotCompared(t *testing.T) {
	// Not parallel: it sets TMPDIR of the whole process (t.Setenv), so that nothing is left outside the test.
	t.Setenv("TMPDIR", t.TempDir())
	for _, name := range []string{"../../example", "../example", "example/one", ".", ".."} {
		t.Run(name, func(t *testing.T) {
			text := replacedOnce(t, openText(t), "  EXAMPLE_C {}\n", fmt.Sprintf("  %q {\n    jetstream: enabled\n  }\n", name))
			require.Contains(t, refusalWithoutAReading(t, text), fmt.Sprintf("keep the store of the account %q", name))
		})
	}
}

// A file without its own entry, or with the entry of another text, is compared with no server, though
// every server runs it and names what it holds.
func TestLiveAccountsOfAFileThatDoesNotNameItselfAreNotCompared(t *testing.T) {
	t.Parallel()
	text := openText(t)
	before := string(named(t, configMap, text))
	entry, err := natslayout.FileEntryOf([]byte(before))
	require.NoError(t, err)
	for name, row := range map[string]struct{ file, entry string }{
		"no entry":           {text, ""},
		"an entry of before": {replacedOnce(t, before, "  EXAMPLE_C {}\n", ""), entry},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub, readings := hubNaming(t, []byte(row.file), row.entry, nil)
			require.Contains(t, refusal(t, testwait.Context(t), hub, false), natslayout.FileEntryKey)
			require.Zero(t, *readings)
		})
	}
}

// A reader that gives back other servers than the hub's, or one twice, gives no complete reading,
// whatever the servers in it run.
func TestLiveAccountsOfAReaderWithOtherServersAreNotCompared(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		change func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts
		named  string
	}{
		"one left out": {func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts { return servers[:2] }, `"n3" did not answer`},
		"one twice": {func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts {
			return append(servers, servers[0])
		}, `"n1" answered twice`},
		"one more": {func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts {
			more := servers[0]
			more.Name = "n4"
			return append(servers, more)
		}, `"n4" answered and is no server of the hub`},
		"one without an id": {func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts {
			servers[1].Before.ID, servers[1].After.ID = "", ""
			return servers
		}, `"n2" gave no id`},
		"one that said another thing of itself": {func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts {
			servers[1].After.Metadata = maps.Clone(servers[1].After.Metadata)
			servers[1].After.Metadata["region"] = "example"
			delete(servers[1].Accounts, "EXAMPLE_A")
			return servers
		}, `"n2" said another thing of itself`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub, readings := answeringHub(t, openFile(t), nil)
			ctx, end := context.WithCancel(testwait.Context(t))
			defer end()
			read := hub.Read
			hub.Read = func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
				servers, err := read(ctx)
				if *readings == 2 {
					end()
				}
				return row.change(servers), err
			}
			require.Contains(t, refusal(t, ctx, hub, false), row.named)
			require.Equal(t, 2, *readings)
		})
	}
}

// Nothing is said of a hub whose file changes while its servers are read, also where each read of the
// file gives the same bytes in memory.
func TestLiveAccountsAreNotComparedWithAFileThatChanges(t *testing.T) {
	t.Parallel()
	first, second := openFile(t), named(t, "another-config", openText(t))
	for name, given := range map[string]func(file []byte) []byte{
		"in bytes of its own": bytes.Clone,
		"in the same bytes": func() func(file []byte) []byte {
			held := make([]byte, len(first))
			return func(file []byte) []byte { return held[:copy(held, file)] }
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub, readings := answeringHub(t, first, nil)
			hub.File = func(context.Context) ([]byte, error) {
				if *readings > 0 {
					return given(second), nil
				}
				return given(first), nil
			}
			require.Contains(t, refusal(t, testwait.Context(t), hub, false), "changed")
			require.Equal(t, 1, *readings)
		})
	}
}

// Compare waits until its context ends, so it takes none that never does. A hub with no server would
// match whatever its file says.
func TestLiveAccountsNeedADeadlineAndAServer(t *testing.T) {
	t.Parallel()
	hub, readings := answeringHub(t, openFile(t), nil)
	_, err := natsproof.Compare(context.Background(), hub)
	require.ErrorContains(t, err, "deadline")
	hub.Servers = nil
	hub.Read = func(context.Context) ([]natscensus.ServerAccounts, error) { *readings++; return nil, nil }
	_, err = natsproof.Compare(testwait.Context(t), hub)
	require.ErrorContains(t, err, "no server")
	require.Zero(t, *readings)
}

// Of two runs at one time, the one that began first writes nothing once the other has begun, whether or
// not a proof stood at the start.
func TestLiveAccountsAreProvedByTheRunThatBeganLast(t *testing.T) {
	t.Parallel()
	for name, data := range map[string]map[string]string{
		"with a proof at the start": {natsproof.LayoutKey: "an old proof"},
		"with no proof":             {},
		"with no data":              nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			held := &proofs{data: data}
			var second string
			hub, _ := answeringHub(t, openFile(t), func(int, []natscensus.ServerAccounts) {
				version, err := natsproof.Remove(t.Context(), held)
				require.NoError(t, err)
				second = version
			})
			hub.Proofs = held
			_, err := natsproof.Prove(testwait.Context(t), hub)
			require.ErrorContains(t, err, "another run")
			require.NotErrorIs(t, err, natsproof.ErrDiffers)
			_, ok := held.proof(t)
			require.False(t, ok)

			digest := strings.Repeat("0a", 32)
			require.NoError(t, natsproof.Write(t.Context(), held, second, digest))
			proof, _ := held.proof(t)
			require.Equal(t, digest, proof)
		})
	}
}

// A run that cannot remove the last proof reads nothing of the hub.
func TestLiveAccountsAreNotReadWhileAnOldProofStands(t *testing.T) {
	t.Parallel()
	hub, readings := answeringHub(t, openFile(t), nil)
	hub.File = func(context.Context) ([]byte, error) { *readings++; return nil, nil }
	hub.Proofs.(*proofs).refused = errors.New("forbidden")
	_, err := natsproof.Prove(testwait.Context(t), hub)
	require.ErrorContains(t, err, "forbidden")
	require.Zero(t, *readings)
}

// A caller that lost the error of the comparison holds no digest, and writes no proof.
func TestLiveAccountsAreNotProvedByAnythingButADigest(t *testing.T) {
	t.Parallel()
	digest := strings.Repeat("0a", 32)
	for _, text := range []string{"", digest[1:], digest + "0", strings.ToUpper(digest), digest + "\n"} {
		store := &proofs{data: map[string]string{natsproof.LayoutKey: "an old proof", "other": "kept"}}
		version, err := natsproof.Remove(t.Context(), store)
		require.NoError(t, err)
		require.ErrorContains(t, natsproof.Write(t.Context(), store, version, text), "no digest")
		_, ok := store.proof(t)
		require.False(t, ok, "%q", text)
		require.NoError(t, natsproof.Write(t.Context(), store, version, digest))
	}
}

// The server that reads the file in this process writes no line of a log: it would name crossings.
func TestLiveAccountsAreComparedWithoutALogLine(t *testing.T) {
	// Not parallel: it takes the process's standard output and error.
	path := filepath.Join(t.TempDir(), "output")
	output, err := os.Create(path)
	require.NoError(t, err)
	stdout, stderr, logged := os.Stdout, os.Stderr, log.Writer()
	os.Stdout, os.Stderr = output, output
	log.SetOutput(output)
	hub, _ := answeringHub(t, openFile(t), func(_ int, servers []natscensus.ServerAccounts) {
		delete(servers[0].Accounts, "EXAMPLE_A")
		servers[1].Accounts["EXAMPLE_A"] = changedOnce(t, servers[1].Accounts["EXAMPLE_A"], "example.project-7.open", "example.project-7.closed")
	})
	_, compared := natsproof.Compare(testwait.Context(t), hub)
	os.Stdout, os.Stderr = stdout, stderr
	log.SetOutput(logged)
	require.NoError(t, output.Close())
	require.ErrorIs(t, compared, natsproof.ErrDiffers)
	text, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Empty(t, string(text))
}

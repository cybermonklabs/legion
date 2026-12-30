package natsproof_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

type answers func(reading int, servers []natscensus.ServerAccounts)

func answeringHub(t *testing.T, file []byte, change answers) (natsproof.Hub, *int) {
	t.Helper()
	accounts, err := natsproof.Loaded(file)
	require.NoError(t, err)
	entry, err := natslayout.FileEntryOf(file)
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

func openFile(t *testing.T) []byte {
	t.Helper()
	return named(t, configMap, openText(t))
}

func changedOnce(t *testing.T, raw json.RawMessage, from, to string) json.RawMessage {
	t.Helper()
	return json.RawMessage(replacedOnce(t, string(raw), from, to))
}

// A server that reloads has none of an account's entries for a moment. So accounts that differ are read
// once more, and only once. Where the caller's time ends before that, nothing is said to differ.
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

// The form of an answer says nothing: a reader of the monitoring port gets it with line breaks.
func TestLiveAccountsAreComparedByTheirValues(t *testing.T) {
	t.Parallel()
	hub, _ := answeringHub(t, openFile(t), func(_ int, servers []natscensus.ServerAccounts) {
		for name, raw := range servers[1].Accounts {
			var indented bytes.Buffer
			require.NoError(t, json.Indent(&indented, raw, "", "  "))
			servers[1].Accounts[name] = indented.Bytes()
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
	for name, row := range map[string]struct{ from, to, hidden string }{
		"a limit":                       {"  EXAMPLE_C {}\n", "  EXAMPLE_C {\n    limits {\n      max_connections: 5\n    }\n  }\n", `account "EXAMPLE_C": limits`},
		"the place of an account token": {openExport, `{"service": "example.*.open", "account_token_position": 2}`, `account "EXAMPLE_A": an export: account_token_position`},
		"a latency sample":              {openExport, `{"service": "example.project-7.open", "latency": "example.latency"}`, `account "EXAMPLE_A": an export: latency`},
		"a shared import":               {firstImport, strings.TrimSuffix(firstImport, "}") + `, "share": true}`, `account "EXAMPLE_B": an import: share`},
		"a traced import":               {firstImport, strings.TrimSuffix(firstImport, "}") + `, "allow_trace": true}`, `account "EXAMPLE_B": an import: allow_trace`},
		"a JetStream limit":             {"  EXAMPLE_C {}\n", "  EXAMPLE_C {\n    jetstream {\n      max_streams: 5\n    }\n  }\n", `account "EXAMPLE_C": a jetstream`},
		"a setting of no server":        {"  EXAMPLE_C {}\n", "  EXAMPLE_C {\n    example_setting: 5\n  }\n", `account "EXAMPLE_C": example_setting`},
		"an option of the server":       {"  timeout: 2\n}\n", "  timeout: 2\n}\nmax_payload: 1024\n", "the top level: max_payload"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := named(t, configMap, replacedOnce(t, openText(t), row.from, row.to))
			hub, readings := answeringHub(t, openFile(t), nil)
			hub.File = func(context.Context) ([]byte, error) { return file, nil }
			require.Contains(t, refusal(t, testwait.Context(t), hub, false), row.hidden)
			require.Zero(t, *readings)
		})
	}
	user, _ := newKey(t)
	for name, row := range map[string]struct{ from, to string }{
		"how long an answer may take": {openExport, `{"service": "example.project-7.open", "response_type": "singleton", "response_threshold": "1m"}`},
		"the link's listener":         {"authorization {\n", "leafnodes {\n  port: -1\n}\nauthorization {\n"},
		"an account's users":          {"  EXAMPLE_C {}\n", "  EXAMPLE_C {\n    users: [\n      {\"nkey\": \"" + user + "\"}\n    ]\n  }\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub, _ := answeringHub(t, named(t, configMap, replacedOnce(t, openText(t), row.from, row.to)), nil)
			_, err := natsproof.Compare(testwait.Context(t), hub)
			require.NoError(t, err)
		})
	}
}

// A file without its own entry, or with the entry of another text, is compared with no server, though
// each server may run it.
func TestLiveAccountsOfAFileThatDoesNotNameItselfAreNotCompared(t *testing.T) {
	t.Parallel()
	text := openText(t)
	for name, file := range map[string]string{
		"no entry":           text,
		"an entry of before": replacedOnce(t, string(named(t, configMap, text)), "  EXAMPLE_C {}\n", ""),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub, readings := answeringHub(t, openFile(t), nil)
			hub.File = func(context.Context) ([]byte, error) { return []byte(file), nil }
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

// Nothing is said of a hub whose file changes while its servers are read.
func TestLiveAccountsAreNotComparedWithAFileThatChanges(t *testing.T) {
	t.Parallel()
	first, second := openFile(t), named(t, "another-config", openText(t))
	hub, readings := answeringHub(t, first, nil)
	hub.File = func(context.Context) ([]byte, error) {
		if *readings > 0 {
			return second, nil
		}
		return first, nil
	}
	require.Contains(t, refusal(t, testwait.Context(t), hub, false), "changed")
	require.Equal(t, 1, *readings)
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

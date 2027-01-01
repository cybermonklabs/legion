package natsproof_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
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
	var accounts map[string]json.RawMessage
	readings := 0
	return natsproof.WithoutPause(natsproof.Hub{
		Servers: []string{"n1", "n2", "n3"},
		File:    func(context.Context) ([]byte, error) { return file, nil },
		Read: func(context.Context) ([]natscensus.ServerAccounts, error) {
			if readings++; readings == 1 {
				var err error
				accounts, err = natsproof.Loaded(file)
				require.NoError(t, err)
			}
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

func withoutReaders(hub natsproof.Hub) (natsproof.Hub, natsproof.Look) {
	ids, read := map[string]string{}, hub.Read
	hub.Read = func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
		servers, err := read(ctx)
		for _, server := range servers {
			ids[server.Name] = server.After.ID
		}
		return servers, err
	}
	return hub, natsproof.Look{Stores: []natscensus.Store{declaredStore}, Read: func(context.Context) ([]natscensus.JSZ, error) {
		answers := make([]natscensus.JSZ, len(hub.Servers))
		for i, name := range hub.Servers {
			answers[i] = natscensus.JSZ{Server: name, Data: fmt.Appendf(nil, `{"server_id": %q}`, cmp.Or(ids[name], "ID-"+name))}
		}
		return answers, nil
	}}
}

func compare(ctx context.Context, hub natsproof.Hub) (string, error) {
	hub, look := withoutReaders(hub)
	return natsproof.Compare(ctx, hub, look)
}

func prove(ctx context.Context, hub natsproof.Hub) (string, error) {
	hub, look := withoutReaders(hub)
	return natsproof.Prove(ctx, hub, look)
}

func refusal(t *testing.T, ctx context.Context, hub natsproof.Hub, differs bool) string {
	t.Helper()
	digest, err := prove(ctx, hub)
	return hub.Proofs.(*proofs).requireNone(t, digest, err, differs)
}

func refusalWithoutAReading(t *testing.T, text string) string {
	t.Helper()
	hub, readings := answeringHub(t, named(t, configMap, text), nil)
	refused := refusal(t, testwait.Context(t), hub, false)
	require.Zero(t, *readings, refused)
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
	_, err := compare(testwait.Context(t), hub)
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

// A difference counts where two looks, one after the other, show it on the same server, in the same
// account and of the same kind, whatever else either of them shows. A reading in between that is not
// complete, or in which that account cannot be read, shows nothing of it. While one difference has been
// shown once alone, the hub is read again, and where the caller's time ends before, that one is named
// apart. What counts, and the other file that a server named last, stay named beside whatever ends the
// readings, until a later look or name says otherwise.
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
	unknown := func(server int, account string) reading {
		return func(servers []natscensus.ServerAccounts) error {
			name := fmt.Sprintf(`"account_name":%q`, account)
			servers[server].Accounts[account] = changedOnce(t, servers[server].Accounts[account], name, name+`,"example_field":1`)
			return nil
		}
	}
	another := func(servers []natscensus.ServerAccounts) error {
		servers[0].After.Metadata = map[string]string{natslayout.FileEntryKey: ""}
		return nil
	}
	silent := func(servers []natscensus.ServerAccounts) error {
		servers[0].Before.ID, servers[0].After.ID = "", ""
		return nil
	}
	failed := func(servers []natscensus.ServerAccounts) error {
		clear(servers)
		return natscensus.ErrServerSilent
	}
	failedAfter := func(said reading) reading {
		return func(servers []natscensus.ServerAccounts) error {
			clear(servers[1:2])
			return errors.Join(said(servers), natscensus.ErrServerSilent)
		}
	}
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
		"around an unknown field of the account": {[]reading{export, unknown(2, "EXAMPLE_A"), export}, lacksExport, false},
		"beside an unknown field of the server": {[]reading{together(export, unknown(2, "EXAMPLE_B")), together(export, unknown(2, "EXAMPLE_B"))},
			lacksExport + `; and could not compare: "n3" (nats-server 1.2.3) account "EXAMPLE_B": its answer holds the field`, false},
		"after an unknown field of the server": {[]reading{together(unknown(2, "EXAMPLE_A"), lacks(2, "EXAMPLE_C")), together(unknown(2, "EXAMPLE_A"), lacks(2, "EXAMPLE_C"))},
			`"n3" (nats-server 1.2.3) lacks the account "EXAMPLE_C"; and could not compare: "n3" (nats-server 1.2.3) account "EXAMPLE_A": its answer holds the field`, false},
		"of a file before an error of the reader": {[]reading{another, failed, failed},
			`"n1" (nats-server 1.2.3) runs another file: it named "example-config`, true},
		"of a file that it names no longer": {[]reading{another, failed, right}, "", false},
		"of a file beside a server that is silent": {[]reading{failedAfter(another), failedAfter(another)},
			`"n1" (nats-server 1.2.3) runs another file: it named "example-config`, true},
		"of a file in the reading that the time cuts off": {[]reading{export, together(export, lacks(1, "EXAMPLE_B")), failedAfter(another)},
			`; "n3" (nats-server 1.2.3) in the account "EXAMPLE_A" lacks 1 service export`, true},
		"beside an unknown field": {[]reading{together(lacks(0, "EXAMPLE_A"), unknown(1, "EXAMPLE_A")), together(lacks(0, "EXAMPLE_A"), unknown(1, "EXAMPLE_A"))},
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
				return slices.DeleteFunc(servers, func(server natscensus.ServerAccounts) bool { return server.Name == "" }), err
			}
			_, err := compare(ctx, hub)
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

// A reading that the end of the caller's time cut off is no pass, also where every server names the
// file in it, and hides nothing that stands: neither where the hub's file cannot be read then, nor where
// it can. The refusal says why the reading before it could not be compared, or that the time ended.
func TestLiveAccountsAreNotProvedByAReadingThatTheTimeCutsOff(t *testing.T) {
	t.Parallel()
	named := func(servers []natscensus.ServerAccounts) {
		servers[2].Before.Metadata = map[string]string{natslayout.FileEntryKey: ""}
		servers[2].After.Metadata = servers[2].Before.Metadata
	}
	lacking := func(servers []natscensus.ServerAccounts) { delete(servers[0].Accounts, "EXAMPLE_A") }
	unnamed := func(servers []natscensus.ServerAccounts) { servers[1].Before.ID, servers[1].After.ID = "", "" }
	for name, row := range map[string]struct {
		readings []func(servers []natscensus.ServerAccounts)
		says     []string
		differs  bool
	}{
		"where a server named another file before": {[]func([]natscensus.ServerAccounts){named, nil}, []string{"could not compare: read the servers' accounts: "}, false},
		"where a server names another file in it":  {[]func([]natscensus.ServerAccounts){unnamed, named}, []string{`"n3" (nats-server 1.2.3) runs another file`, `could not compare: "n2" gave no id`}, true},
		"where it is the only one":                 {[]func([]natscensus.ServerAccounts){named}, []string{`"n3" (nats-server 1.2.3) runs another file`, "could not compare: read the servers' accounts: "}, true},
		"after two that show a difference and one that is not complete": {[]func([]natscensus.ServerAccounts){lacking, func(servers []natscensus.ServerAccounts) {
			lacking(servers)
			delete(servers[1].Accounts, "EXAMPLE_B")
		}, unnamed, nil}, []string{`"n1" (nats-server 1.2.3) lacks the account "EXAMPLE_A"; and could not compare: "n2" gave no id; no second reading shows again that "n2"`}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for file, readable := range map[string]bool{"the file can be read": true, "the file cannot be read": false} {
				t.Run(file, func(t *testing.T) {
					t.Parallel()
					ctx, end := context.WithCancel(testwait.Context(t))
					defer end()
					hub, readings := answeringHub(t, openFile(t), func(reading int, servers []natscensus.ServerAccounts) {
						if change := row.readings[reading-1]; change != nil {
							change(servers)
						}
					})
					read, get := hub.Read, hub.File
					hub.Read = func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
						servers, err := read(ctx)
						if *readings == len(row.readings) {
							end()
						}
						return servers, errors.Join(err, ctx.Err())
					}
					hub.File = func(ctx context.Context) ([]byte, error) {
						if !readable && ctx.Err() != nil {
							return nil, ctx.Err()
						}
						return get(ctx)
					}
					refused := refusal(t, ctx, hub, row.differs)
					require.Equal(t, len(row.readings), *readings)
					for _, says := range row.says {
						require.Contains(t, refused, says)
					}
					require.NotContains(t, refused, "read the hub's file again")
				})
			}
		})
	}
}

// An error of the reader itself is named, also where the caller's time ends at that moment.
func TestLiveAccountsNameTheReadersOwnErrorAtTheEndOfTheTime(t *testing.T) {
	t.Parallel()
	ctx, end := context.WithCancel(testwait.Context(t))
	defer end()
	hub, readings := answeringHub(t, openFile(t), func(_ int, servers []natscensus.ServerAccounts) {
		servers[1].Before.ID, servers[1].After.ID = "", ""
	})
	read := hub.Read
	hub.Read = func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
		servers, err := read(ctx)
		if *readings == 2 {
			end()
			return nil, errors.New("example: no way in")
		}
		return servers, err
	}
	require.Contains(t, refusal(t, ctx, hub, false), "could not compare: read the servers' accounts: example: no way in")
	require.Equal(t, 2, *readings)
}

// What two looks showed stays named where the hub's file cannot be read again.
func TestLiveAccountsThatDifferStayNamedWhereTheFileCannotBeRead(t *testing.T) {
	t.Parallel()
	file := openFile(t)
	hub, readings := answeringHub(t, file, func(reading int, servers []natscensus.ServerAccounts) {
		delete(servers[0].Accounts, "EXAMPLE_A")
		if reading == 2 {
			delete(servers[1].Accounts, "EXAMPLE_B")
		}
	})
	hub.File = func(context.Context) ([]byte, error) {
		if *readings == 3 {
			return nil, errors.New("example: no answer")
		}
		return file, nil
	}
	refused := refusal(t, testwait.Context(t), hub, true)
	require.Contains(t, refused, `"n1" (nats-server 1.2.3) lacks the account "EXAMPLE_A"; and could not compare: read the hub's file again: example: no answer`)
	require.Equal(t, 3, *readings)

	hub, readings = answeringHub(t, file, nil)
	hub.File = func(context.Context) ([]byte, error) {
		if *readings == 1 {
			return nil, errors.New("example: no answer")
		}
		return file, nil
	}
	require.Contains(t, refusal(t, testwait.Context(t), hub, false), "read the hub's file again: example: no answer")
	require.Equal(t, 1, *readings)

	hub, readings = failingOnceOnAnotherFile(t, file)
	hub.File = func(context.Context) ([]byte, error) {
		if *readings > 0 {
			return nil, errors.New("example: no answer")
		}
		return file, nil
	}
	refused = refusal(t, testwait.Context(t), hub, true)
	require.Contains(t, refused, `"n1" (nats-server 1.2.3) runs another file`)
	require.Contains(t, refused, "could not compare: read the servers' accounts: "+natscensus.ErrServerSilent.Error()+"; read the hub's file again: example: no answer")
	require.Equal(t, 1, *readings)
}

func failingOnceOnAnotherFile(t *testing.T, file []byte) (natsproof.Hub, *int) {
	t.Helper()
	hub, readings := answeringHub(t, file, func(_ int, servers []natscensus.ServerAccounts) {
		servers[0].After.Metadata = map[string]string{natslayout.FileEntryKey: ""}
	})
	read := hub.Read
	hub.Read = func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
		servers, err := read(ctx)
		return servers, errors.Join(err, natscensus.ErrServerSilent)
	}
	return hub, readings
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
	_, err := compare(testwait.Context(t), hub)
	require.NoError(t, err)

	hub, _ = answeringHub(t, file, func(_ int, servers []natscensus.ServerAccounts) {
		raw := string(servers[2].Accounts["EXAMPLE_C"])
		at := strings.Index(raw, own)
		shared := strings.Index(raw[at:], `"share":true`)
		require.Positive(t, shared)
		servers[2].Accounts["EXAMPLE_C"] = json.RawMessage(raw[:at+shared] + `"share":false` + raw[at+shared+len(`"share":true`):])
	})
	_, err = compare(testwait.Context(t), hub)
	require.ErrorIs(t, err, natsproof.ErrDiffers)
	require.ErrorContains(t, err, `"n3" (nats-server 1.2.3) in the account "EXAMPLE_C" lacks 1 service import of the file, has 1`)
}

// An import that says who asks is another one than the same import that does not.
func TestLiveAccountsDifferWhereAnImportHidesWhoAsks(t *testing.T) {
	t.Parallel()
	file := named(t, configMap, replacedOnce(t, openText(t), firstImport, with(firstImport, `"share": true`)))
	hub, _ := answeringHub(t, file, func(_ int, servers []natscensus.ServerAccounts) {
		raw := string(servers[2].Accounts["EXAMPLE_B"])
		at := strings.Index(raw, `"subject":"example.project-7.one"`)
		require.Positive(t, at)
		shared := strings.Index(raw[at:], `"share":true`)
		require.Positive(t, shared)
		servers[2].Accounts["EXAMPLE_B"] = json.RawMessage(raw[:at+shared] + `"share":false` + raw[at+shared+len(`"share":true`):])
	})
	_, err := compare(testwait.Context(t), hub)
	require.ErrorIs(t, err, natsproof.ErrDiffers)
	require.ErrorContains(t, err, `"EXAMPLE_B" lacks 1 service import of the file, has 1`)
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
	_, err := compare(testwait.Context(t), hub)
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

func onNoFile(server natscensus.ServerAccounts) natscensus.ServerAccounts {
	server.After.Metadata = nil
	return server
}

// A reader that gives back other servers than the hub's, or one twice, gives no complete reading,
// whatever the servers in it run. Neither the file of such another server nor that of one which answers
// twice is held against the hub.
func TestLiveAccountsOfAReaderWithOtherServersAreNotCompared(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		change func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts
		named  string
		err    error
	}{
		"one left out": {func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts { return servers[:2] }, `"n3" did not answer`, nil},
		"one twice": {func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts {
			return append(servers, onNoFile(servers[0]))
		}, `"n1" answered twice`, nil},
		"one more": {func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts {
			more := onNoFile(servers[0])
			more.Name = "n4"
			return append(servers, more)
		}, `"n4" answered and is no server of the hub`, nil},
		"one more beside a silent one": {func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts {
			servers[2].Name = "n4"
			return servers
		}, `"n4" answered and is no server of the hub`, natscensus.ErrServerSilent},
		"one without an id": {func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts {
			servers[1].Before.ID, servers[1].After.ID = "", ""
			return servers
		}, `"n2" gave no id`, nil},
		"one that said another thing of itself": {func(servers []natscensus.ServerAccounts) []natscensus.ServerAccounts {
			servers[1].After.Metadata = maps.Clone(servers[1].After.Metadata)
			servers[1].After.Metadata["region"] = "example"
			delete(servers[1].Accounts, "EXAMPLE_A")
			return servers
		}, `"n2" said another thing of itself`, nil},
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
				return row.change(servers), cmp.Or(row.err, err)
			}
			require.Contains(t, refusal(t, ctx, hub, false), row.named)
			require.Equal(t, 2, *readings)
		})
	}
}

// Nothing is said of a hub whose file changes while its servers are read, also where each read of the
// file gives the same bytes in memory, and where a server names the changed file in a reading that fails
// or that the end of the caller's time cuts off.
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

			file := hub.File
			hub, readings = failingOnceOnAnotherFile(t, first)
			hub.File = file
			require.Contains(t, refusal(t, testwait.Context(t), hub, false), "changed")

			hub, readings = failingOnceOnAnotherFile(t, first)
			hub.File = file
			ctx, end := context.WithCancel(testwait.Context(t))
			defer end()
			read := hub.Read
			hub.Read = func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
				servers, err := read(ctx)
				end()
				return servers, errors.Join(err, ctx.Err())
			}
			refused := refusal(t, ctx, hub, false)
			require.Contains(t, refused, "changed")
			require.NotContains(t, refused, `"n`)
			require.Equal(t, 1, *readings)
		})
	}
}

// Compare waits until its context ends, so it takes none that never does. A hub with no server would
// match whatever its file says.
func TestLiveAccountsNeedADeadlineAndAServer(t *testing.T) {
	t.Parallel()
	hub, readings := answeringHub(t, openFile(t), nil)
	_, err := compare(context.Background(), hub)
	require.ErrorContains(t, err, "deadline")
	hub.Servers = nil
	hub.Read = func(context.Context) ([]natscensus.ServerAccounts, error) { *readings++; return nil, nil }
	_, err = compare(testwait.Context(t), hub)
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
				run, err := natsproof.Remove(t.Context(), held)
				require.NoError(t, err)
				second = run
			})
			hub.Proofs = held
			_, err := prove(testwait.Context(t), hub)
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

// A run looks at its mark before it writes the proof. Where another run begins between the two, the write
// fails and no proof stands.
func TestLiveAccountsAreNotProvedWhereAnotherRunBeginsAfterTheLook(t *testing.T) {
	t.Parallel()
	held := &proofs{}
	run, err := natsproof.Remove(t.Context(), held)
	require.NoError(t, err)
	var second string
	held.proving = func() {
		second, err = natsproof.Remove(t.Context(), held)
		require.NoError(t, err)
	}
	require.ErrorContains(t, natsproof.Write(t.Context(), held, run, strings.Repeat("0a", 32)), "has been modified")
	require.NotEmpty(t, second)
	_, ok := held.proof(t)
	require.False(t, ok)
}

// A change of another key while the accounts are compared does not stop the proof, and stays.
func TestLiveAccountsAreProvedWhereAnotherKeyChanges(t *testing.T) {
	t.Parallel()
	held := &proofs{data: map[string]string{"other": "before"}}
	hub, _ := answeringHub(t, openFile(t), func(int, []natscensus.ServerAccounts) {
		object, err := held.Get(t.Context())
		require.NoError(t, err)
		object.Data["other"] = "after"
		_, err = held.Update(t.Context(), object)
		require.NoError(t, err)
	})
	hub.Proofs = held
	digest, err := prove(testwait.Context(t), hub)
	require.NoError(t, err)
	object, err := held.Get(t.Context())
	require.NoError(t, err)
	require.Equal(t, digest, object.Data[natsproof.LayoutKey])
	require.Equal(t, "after", object.Data["other"])
}

// A run that cannot remove the last proof reads nothing of the hub.
func TestLiveAccountsAreNotReadWhileAnOldProofStands(t *testing.T) {
	t.Parallel()
	hub, readings := answeringHub(t, openFile(t), nil)
	hub.File = func(context.Context) ([]byte, error) { *readings++; return nil, nil }
	hub.Proofs.(*proofs).refused = errors.New("forbidden")
	_, err := prove(testwait.Context(t), hub)
	require.ErrorContains(t, err, "forbidden")
	require.Zero(t, *readings)
}

// A caller that lost the error of the comparison holds no digest, and writes no proof.
func TestLiveAccountsAreNotProvedByAnythingButADigest(t *testing.T) {
	t.Parallel()
	digest := strings.Repeat("0a", 32)
	for _, text := range []string{"", digest[1:], digest + "0", strings.ToUpper(digest), digest + "\n"} {
		store := &proofs{data: map[string]string{natsproof.LayoutKey: "an old proof", "other": "kept"}}
		run, err := natsproof.Remove(t.Context(), store)
		require.NoError(t, err)
		require.ErrorContains(t, natsproof.Write(t.Context(), store, run, text), "no digest")
		_, ok := store.proof(t)
		require.False(t, ok, "%q", text)
		require.NoError(t, natsproof.Write(t.Context(), store, run, digest))
	}
}

// A deploy that changes the servers takes the proof away, and a run that began before it cannot write.
func TestAccountGateCompareWithdrawalTakesTheProofAndStopsARunInFlight(t *testing.T) {
	t.Parallel()
	digest := strings.Repeat("a", 64)
	t.Run("a proof", func(t *testing.T) {
		t.Parallel()
		held := &proofs{data: map[string]string{natsproof.LayoutKey: digest, "other": "kept"}}
		require.NoError(t, natsproof.Withdraw(t.Context(), held))
		require.NotContains(t, held.data, natsproof.LayoutKey)
		require.Equal(t, "kept", held.data["other"])
	})
	t.Run("a run in flight", func(t *testing.T) {
		t.Parallel()
		held := &proofs{data: map[string]string{}}
		run, err := natsproof.Remove(t.Context(), held)
		require.NoError(t, err)
		require.NoError(t, natsproof.Withdraw(t.Context(), held))
		require.ErrorContains(t, natsproof.Write(t.Context(), held, run, digest), "another run may have begun")
		require.NotContains(t, held.data, natsproof.LayoutKey)
	})
	t.Run("nothing to take away", func(t *testing.T) {
		t.Parallel()
		held := &proofs{data: map[string]string{"other": "kept"}, refused: errors.New("example: no write")}
		require.NoError(t, natsproof.Withdraw(t.Context(), held))
	})
	t.Run("no way in", func(t *testing.T) {
		t.Parallel()
		held := &proofs{data: map[string]string{natsproof.LayoutKey: digest}, refused: errors.New("example: no write")}
		require.ErrorContains(t, natsproof.Withdraw(t.Context(), held), natsproof.ProofsConfigMap+": example: no write")
	})
}

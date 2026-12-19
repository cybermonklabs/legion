//go:build unix

package sweep_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/sweep"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// exampleHooks is the example hooks of each kind the hook list can name, example hooks and no real
// one: an App's are proctest's two example Apps, each of which an installation could configure
// alone. A kind the hooks package declares later fails the walk below until it has an entry here.
var exampleHooks = map[hooks.Kind][]hooks.Hook{
	hooks.App:          {proctest.FirstApp.Hook, proctest.SecondApp.Hook},
	hooks.Repository:   {{Kind: hooks.Repository, Owner: "example-org/example-repo", ID: "600000001", Profile: "intake-example-repository-hook"}},
	hooks.Organization: {{Kind: hooks.Organization, Owner: "example-org", ID: "700000001", Profile: "intake-example-organization-hook"}},
}

// exampleList is the hook list file of entries, as the inventory command prints it and the
// processor reads it (hooks.Parse).
func exampleList(t *testing.T, entries ...hooks.Hook) hooks.List {
	t.Helper()
	data, err := json.Marshal(map[string]any{"hooks": entries})
	require.NoError(t, err)
	list, err := hooks.Parse(data)
	require.NoError(t, err, "read the example hook list %s", data)
	return list
}

// appEntry is hook's entry of a hook list file, written out with the format's member names.
func appEntry(t *testing.T, hook hooks.Hook) string {
	t.Helper()
	installations, err := json.Marshal(hook.Installations)
	require.NoError(t, err)
	return fmt.Sprintf(`{"kind": %q, "owner": %q, "id": %q, "app_id": %q, "profile": %q, "installations": %s}`, hook.Kind, hook.Owner, hook.ID, hook.AppID, hook.Profile, installations)
}

// A caller may change its fixtures without changing another caller's installation map.
// This test stays serial because a broken helper would mutate the shared example Apps.
func TestExampleAppHelpersKeepInstallationMapsIndependent(t *testing.T) {
	want, err := json.Marshal(proctest.ExampleApps())
	require.NoError(t, err)
	wantList, err := json.Marshal(proctest.HookList())
	require.NoError(t, err)
	change := func(hook hooks.Hook) {
		t.Helper()
		require.NotEmpty(t, hook.Installations)
		for account, id := range hook.Installations {
			t.Cleanup(func() { hook.Installations[account] = id })
			hook.Installations[account] = 0
		}
	}
	for _, app := range proctest.ExampleApps() {
		change(app.Hook)
	}
	for _, hook := range proctest.HookList() {
		change(hook)
	}
	got, err := json.Marshal(proctest.ExampleApps())
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(got))
	gotList, err := json.Marshal(proctest.HookList())
	require.NoError(t, err)
	require.JSONEq(t, string(wantList), string(gotList))
}

// Every kind of hook the hook list can name has a sweep, or the processor refuses to start on a
// list that names it (R12). Each of two different example Apps, configured alone in a run of its
// own, starts one sweep of that App's hook with its own webhook id, App id and profile entry, so a
// fixed App name, id or profile entry fails one of the two runs; a list of a repository's hook or
// an organization's, for which no sweep is built at this head, is refused, alone or beside a
// configured App, naming the hook. The walk reads hooks.Kinds, so a kind added later is held to it
// with no edit here.
func TestEveryConfiguredHookHasASweep(t *testing.T) {
	t.Parallel()
	kinds := hooks.Kinds()
	require.NotEmpty(t, kinds, "the hooks package declares no kind, so the walk held nothing")
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			examples := exampleHooks[kind]
			require.NotEmpty(t, examples, "the test has no example hook of the kind %s: add one to exampleHooks", kind)
			for _, hook := range examples {
				t.Run(hook.Owner, func(t *testing.T) {
					t.Parallel()
					if kind == hooks.App {
						sweeps, err := sweep.Plan(exampleList(t, hook))
						require.NoError(t, err, "the processor refused the App %s, configured alone", hook.Owner)
						require.Equal(t, []hooks.Hook{hook}, sweeps, "the processor starts one sweep, of the configured App %s's hook", hook.Owner)
						return
					}
					for name, list := range map[string]hooks.List{
						"alone":                     exampleList(t, hook),
						"beside the configured App": exampleList(t, proctest.FirstApp.Hook, hook),
					} {
						sweeps, err := sweep.Plan(list)
						require.Error(t, err, "the processor starts on a list that names a %s hook %s, which has no sweep", kind, name)
						require.Contains(t, err.Error(), string(kind), "the refusal names the hook's kind")
						require.Contains(t, err.Error(), hook.Owner, "the refusal names the hook")
						require.Empty(t, sweeps)
					}
				})
			}
		})
	}
}

// The processor refuses to start on a hook list that holds more than one App entry (R12): one
// App's token reaches only its own webhook's deliveries, and a second App has no credential, sweep,
// state or admin listing of its own. No name is checked: of the two example Apps, whichever the
// list holds second is refused, named by its slug and its webhook id, and the one it holds first is
// not named. In the order that holds SecondApp second, the extra App's App id is the first App's
// webhook id. The control is each example App alone.
func TestTheProcessorRefusesASecondAppOnItsHookList(t *testing.T) {
	t.Parallel()
	first, second := proctest.FirstApp.Hook, proctest.SecondApp.Hook
	for _, order := range []struct{ kept, extra hooks.Hook }{
		{kept: first, extra: second},
		{kept: second, extra: first},
	} {
		t.Run(order.kept.Owner+" first", func(t *testing.T) {
			t.Parallel()
			sweeps, err := sweep.Plan(exampleList(t, order.kept, order.extra))
			require.Error(t, err, "the processor starts on a list of two Apps")
			require.Contains(t, err.Error(), order.extra.Owner, "the refusal names the extra App")
			require.Contains(t, err.Error(), order.extra.ID, "the refusal names the extra App's webhook id")
			require.NotContains(t, err.Error(), order.kept.Owner, "the refusal names the App the list holds first")
			require.NotContains(t, err.Error(), order.kept.ID, "the refusal names the webhook id of the App the list holds first")
			require.Empty(t, sweeps)
		})
	}
	for _, app := range proctest.ExampleApps() {
		t.Run("control: "+app.Hook.Owner+" alone", func(t *testing.T) {
			t.Parallel()
			sweeps, err := sweep.Plan(exampleList(t, app.Hook))
			require.NoError(t, err)
			require.Equal(t, []hooks.Hook{app.Hook}, sweeps)
		})
	}
}

// An App entry of the hook list names its webhook id (id) and its App id (app_id) apart, and the
// webhook id alone is the key of each reader of the list (R12): a delivery from the App carries the
// webhook id as X-GitHub-Hook-ID, which the receiver labels the delivery by, and the App id as
// X-GitHub-Hook-Installation-Target-ID; the sweep's hook label, the lookup of a stored delivery's
// hook and the sweep's lease take the webhook id; and none of them reads the App id in its place,
// also where an entry's App id is another hook's webhook id (SecondApp's App id is FirstApp's
// webhook id). An App entry with no app_id, no profile, or no installations is refused, naming it,
// and so is an entry that writes either id under a name the format does not have. Installation ids
// must be positive int64 values, decoded unchanged.
func TestTheHookListKeepsTheWebhookIDApartFromTheAppID(t *testing.T) {
	t.Parallel()
	first, second := proctest.FirstApp.Hook, proctest.SecondApp.Hook
	for _, app := range []hooks.Hook{first, second} {
		require.NotEqual(t, app.ID, app.AppID, "the example App %s's webhook id is its App id, so no row tells them apart", app.Owner)
	}
	require.Equal(t, first.ID, second.AppID, "no example App's App id is another hook's webhook id")

	t.Run("an App entry's id and app_id are read apart from the file its setting names", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "hooks.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"hooks": [`+appEntry(t, first)+`, `+appEntry(t, second)+`]}`), 0o600))
		list, err := hooks.Load(path)
		require.NoError(t, err)
		require.Equal(t, hooks.List{first, second}, list)
	})

	t.Run("a repository's and an organization's entry need no app_id", func(t *testing.T) {
		t.Parallel()
		list, err := hooks.Parse([]byte(`{"hooks": [` +
			`{"kind": "repository", "owner": "example-org/example-repo", "id": "600000001", "profile": "intake-example-repository-hook"}, ` +
			`{"kind": "organization", "owner": "example-org", "id": "700000001", "profile": "intake-example-organization-hook"}]}`))
		require.NoError(t, err)
		require.Equal(t, hooks.List{exampleHooks[hooks.Repository][0], exampleHooks[hooks.Organization][0]}, list)
	})

	t.Run("a delivery from each App carries its webhook id as the hook id and its App id as the target id", func(t *testing.T) {
		t.Parallel()
		for _, app := range []hooks.Hook{first, second} {
			headers := proctest.GitHubHeaders(app)
			require.Equal(t, app.ID, headers["X-GitHub-Hook-ID"], "the hook id of %s's delivery", app.Owner)
			require.Equal(t, app.AppID, headers["X-GitHub-Hook-Installation-Target-ID"], "the target id of %s's delivery", app.Owner)
			require.Equal(t, "integration", headers["X-GitHub-Hook-Installation-Target-Type"], "the target type of %s's delivery", app.Owner)
		}
	})

	t.Run("the sweep's hook label and the lookup of a stored delivery's hook take the webhook id", func(t *testing.T) {
		t.Parallel()
		list := exampleList(t, first, second, exampleHooks[hooks.Repository][0])
		for _, app := range []hooks.Hook{first, second} {
			require.Equal(t, app.ID, sweep.HookLabel(app), "%s's hook label", app.Owner)
			found, ok := list.Lookup(proctest.GitHubHeaders(app)["X-GitHub-Hook-ID"])
			require.True(t, ok, "the hook of %s's delivery is not on the list", app.Owner)
			require.Equal(t, app, found, "the hook of %s's delivery", app.Owner)
		}
		found, ok := list.Lookup(second.AppID)
		require.True(t, ok)
		require.Equal(t, first, found, "the lookup of %s found the App whose App id it is, not the hook whose webhook id it is", second.AppID)
		_, ok = list.Lookup(first.AppID)
		require.False(t, ok, "the lookup found a hook by %s's App id", first.Owner)
	})

	t.Run("the sweep's lease takes the webhook id", func(t *testing.T) {
		t.Parallel()
		require.NotEqual(t, sweep.LeaseName(first), sweep.LeaseName(second), "the two Apps' sweeps share one lease")
		for _, app := range []hooks.Hook{first, second} {
			require.Equal(t, sweep.LeaseName(hooks.Hook{Kind: app.Kind, ID: app.ID}), sweep.LeaseName(app), "%s's lease is named by more than its kind and its webhook id", app.Owner)
			require.Contains(t, sweep.LeaseName(app), app.ID, "%s's lease does not name its webhook id", app.Owner)
		}
	})

	t.Run("an App entry's installations are read as the exact typed map", func(t *testing.T) {
		t.Parallel()
		list, err := hooks.Parse([]byte(`{"hooks": [` + appEntry(t, second) + `, ` +
			`{"kind":"app","owner":"example-app-one","id":"500000001","app_id":"900000001","profile":"intake-example-app-one-hook",` +
			`"installations":{"example-account":1,"other-account":9007199254740993,"largest-account":9223372036854775807}}]}`))
		require.NoError(t, err)
		want := first
		want.Installations = map[string]int64{"example-account": 1, "other-account": 9007199254740993, "largest-account": 1<<63 - 1}
		require.Equal(t, hooks.List{second, want}, list)
	})

	for name, installations := range map[string]string{
		"missing":     "",
		"null":        `, "installations": null`,
		"empty":       `, "installations": {}`,
		"string":      `, "installations": {"example-account": "1"}`,
		"zero":        `, "installations": {"example-account": 0}`,
		"negative":    `, "installations": {"example-account": -1}`,
		"fraction":    `, "installations": {"example-account": 1.5}`,
		"above int64": `, "installations": {"example-account": 9223372036854775808}`,
		"below int64": `, "installations": {"example-account": -9223372036854775809}`,
	} {
		t.Run("refused installations: "+name, func(t *testing.T) {
			t.Parallel()
			entry := `{"kind":"app","owner":"example-app-one","id":"500000001","app_id":"900000001","profile":"intake-example-app-one-hook"` + installations + `}`
			list, err := hooks.Parse([]byte(`{"hooks": [` + appEntry(t, second) + `, ` + entry + `]}`))
			require.Error(t, err, "the list was read with %s installations", name)
			require.Contains(t, err.Error(), "installations", "the refusal names the map")
			require.Contains(t, err.Error(), "entry 2", "the refusal names the entry's position")
			require.Contains(t, err.Error(), first.String(), "the refusal names the entry")
			require.NotContains(t, err.Error(), second.Owner, "the refusal names the well-formed entry")
			require.Nil(t, list, "the refused list returned an accepted prefix")
		})
	}

	for name, refused := range map[string]struct{ entry, names string }{
		"an App entry with no app_id":                     {entry: `{"kind": "app", "owner": "example-app-one", "id": "500000001", "profile": "intake-example-app-one-hook", "installations": {"example-account": 1}}`, names: "app_id"},
		"an App entry with an empty app_id":               {entry: `{"kind": "app", "owner": "example-app-one", "id": "500000001", "app_id": "", "profile": "intake-example-app-one-hook", "installations": {"example-account": 1}}`, names: "app_id"},
		"an App entry with no profile":                    {entry: `{"kind": "app", "owner": "example-app-one", "id": "500000001", "app_id": "900000001", "installations": {"example-account": 1}}`, names: "profile"},
		"an entry whose webhook id is written as hook_id": {entry: `{"kind": "app", "owner": "example-app-one", "hook_id": "500000001", "app_id": "900000001", "profile": "intake-example-app-one-hook", "installations": {"example-account": 1}}`, names: "hook_id"},
		"an entry whose App id is written as appId":       {entry: `{"kind": "app", "owner": "example-app-one", "id": "500000001", "appId": "900000001", "profile": "intake-example-app-one-hook", "installations": {"example-account": 1}}`, names: "appId"},
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			t.Parallel()
			list, err := hooks.Parse([]byte(`{"hooks": [` + appEntry(t, second) + `, ` + refused.entry + `]}`))
			require.Error(t, err, "the list was read with %s", name)
			require.Contains(t, err.Error(), refused.names, "the refusal names what the entry lacks")
			if refused.names == "app_id" || refused.names == "profile" {
				require.Contains(t, err.Error(), "example-app-one", "the refusal names the entry")
				require.NotContains(t, err.Error(), second.Owner, "the refusal names the well-formed entry")
			}
			require.Nil(t, list)
		})
	}
}

// The hook list refuses an entry of a kind it does not name (R12), naming the entry and its kind,
// so a list that names a hook no reader of the list knows never reaches the processor; an entry
// with no kind is of no kind it names. The control is an entry of each kind hooks.Kinds names.
func TestTheHookListRefusesAnUnknownKind(t *testing.T) {
	t.Parallel()
	for name, entry := range map[string]string{
		"a kind the list does not name": `{"kind": "enterprise", "owner": "example-enterprise", "id": "800000001", "profile": "intake-example-enterprise-hook"}`,
		"no kind":                       `{"owner": "example-enterprise", "id": "800000001", "profile": "intake-example-enterprise-hook"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			list, err := hooks.Parse([]byte(`{"hooks": [` + appEntry(t, proctest.FirstApp.Hook) + `, ` + entry + `]}`))
			require.Error(t, err, "the list was read with %s", name)
			require.Contains(t, err.Error(), "example-enterprise", "the refusal names the entry")
			require.NotContains(t, err.Error(), proctest.FirstApp.Hook.Owner, "the refusal names the well-formed entry")
			if name == "a kind the list does not name" {
				require.Contains(t, err.Error(), `kind "enterprise"`, "the refusal names the kind")
			}
			require.Nil(t, list)
		})
	}
	t.Run("control: an entry of each kind the list names", func(t *testing.T) {
		t.Parallel()
		var entries []hooks.Hook
		for _, kind := range hooks.Kinds() {
			require.NotEmpty(t, exampleHooks[kind], "the test has no example hook of the kind %s: add one to exampleHooks", kind)
			entries = append(entries, exampleHooks[kind][0])
		}
		require.Equal(t, hooks.List(entries), exampleList(t, entries...))
	})
}

// The hook list file is one JSON object and nothing after it but white space (R12): a second
// value, one no reader of the list applies, would be a hook list its author believes is in force,
// and an object that ends at a stray bracket or a word is one its author meant to go on. Each is
// refused, naming where the file goes on. The control is the one object with JSON's white space
// (space, tab, carriage return and line feed) before and after it.
func TestTheHookListRefusesAnythingAfterItsOneObject(t *testing.T) {
	t.Parallel()
	list := `{"hooks": [` + appEntry(t, proctest.FirstApp.Hook) + `]}`
	for name, data := range map[string]string{
		"a second hook list":      list + "\n" + `{"hooks": [` + appEntry(t, proctest.SecondApp.Hook) + `]}`,
		"a second empty object":   list + "{}",
		"a word after the object": list + " trailing",
		"a stray closing brace":   list + "}",
		"a stray closing bracket": list + "\n]",
		"a stray comma":           list + ",",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			read, err := hooks.Parse([]byte(data))
			require.Error(t, err, "the list was read with %s", name)
			require.Contains(t, err.Error(), "after its one JSON object", "the refusal says the file goes on")
			at := len(data) - len(strings.TrimLeft(data[len(list):], " \t\r\n"))
			require.Contains(t, err.Error(), fmt.Sprintf("at offset %d", at), "the refusal names where the file goes on")
			require.Nil(t, read)
		})
	}
	t.Run("control: white space before and after the object", func(t *testing.T) {
		t.Parallel()
		read, err := hooks.Parse([]byte(" \t\r\n" + list + " \t\r\n"))
		require.NoError(t, err)
		require.Equal(t, hooks.List{proctest.FirstApp.Hook}, read)
	})
}

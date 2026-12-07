package sweep_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/sweep"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// exampleHooks is an example hook of each kind the hook list can name, example hooks and no real
// one. A kind the hooks package declares later fails the walk below until it has an entry here.
var exampleHooks = map[hooks.Kind]hooks.Hook{
	hooks.App:          intaketest.AppHook,
	hooks.Repository:   {Kind: hooks.Repository, Owner: "example-org/example-repo", ID: "600000001", Profile: "intake-example-repository-hook"},
	hooks.Organization: {Kind: hooks.Organization, Owner: "example-org", ID: "700000001", Profile: "intake-example-organization-hook"},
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

// Every kind of hook the hook list can name has a sweep, or the processor refuses to start on a
// list that names it (R12 of dispatch://INFRA-8421): a list of legion-envoy's App hook starts that
// hook's sweep, and a list of a repository's hook or an organization's, for which no sweep is
// built at this head, is refused, naming the hook. The walk reads hooks.Kinds, so a kind added
// later is held to it with no edit here.
func TestEveryConfiguredHookHasASweep(t *testing.T) {
	t.Parallel()
	kinds := hooks.Kinds()
	require.NotEmpty(t, kinds, "the hooks package declares no kind, so the walk held nothing")
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			hook, ok := exampleHooks[kind]
			require.True(t, ok, "the test has no example hook of the kind %s: add one to exampleHooks", kind)
			sweeps, err := sweep.Plan(exampleList(t, hook))
			if kind == hooks.App {
				require.NoError(t, err, "the processor refused legion-envoy's App hook")
				require.Equal(t, []hooks.Hook{hook}, sweeps, "the processor starts one sweep, of legion-envoy's App hook")
				return
			}
			require.Error(t, err, "the processor starts on a list that names a %s hook, which has no sweep", kind)
			require.Contains(t, err.Error(), string(kind), "the refusal names the hook's kind")
			require.Contains(t, err.Error(), hook.Owner, "the refusal names the hook")
			require.Empty(t, sweeps)
		})
	}
}

// The processor refuses to start on a hook list that names an App other than legion-envoy (R12):
// one App's token reaches only its own webhook's deliveries, and no second App has a credential,
// a sweep, a state or an admin listing of its own. The refusal names the second App, whichever
// order the list holds them in. The control is legion-envoy's App hook alone.
func TestTheProcessorRefusesASecondAppOnItsHookList(t *testing.T) {
	t.Parallel()
	second := hooks.Hook{Kind: hooks.App, Owner: "another-example-app", ID: "500000002", Profile: "intake-another-example-app-hook"}
	for name, entries := range map[string][]hooks.Hook{
		"legion-envoy first":  {intaketest.AppHook, second},
		"legion-envoy second": {second, intaketest.AppHook},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sweeps, err := sweep.Plan(exampleList(t, entries...))
			require.Error(t, err, "the processor starts on a list of two Apps")
			require.Contains(t, err.Error(), second.Owner, "the refusal names the second App")
			require.Empty(t, sweeps)
		})
	}
	t.Run("control: legion-envoy's App hook alone", func(t *testing.T) {
		t.Parallel()
		sweeps, err := sweep.Plan(exampleList(t, intaketest.AppHook))
		require.NoError(t, err)
		require.Equal(t, []hooks.Hook{intaketest.AppHook}, sweeps)
	})
}

package fixturelock_test

//ci:reads tests/models/fixture/fixture.qnt TestTheLockAgreesWithTheFixtureModel passes it to Quint to generate ITF traces
//ci:reads .github/ci-tools.yaml TestTheLockAgreesWithTheFixtureModel runs the pinned Quint through modelreplay.Quint, whose findQuint reads the .github/ci-tools.yaml pins under repoRoot, the first directory above the package's that holds them (readQuintPins)

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/modelreplay/fixturelock"
)

// clients matches CLIENTS in tests/models/fixture/fixture.qnt.
var clients = []string{"a", "b"}

func TestTheLockAgreesWithTheFixtureModel(t *testing.T) {
	opts := modelreplay.RunOptions{
		Main: "tests/models/fixture/fixture.qnt", Seed: "0x51a7", Traces: 4, Samples: 100, Steps: 12,
	}
	t.Logf("Quint replay seed=%s, traces=%d, samples=%d, steps=%d", opts.Seed, opts.Traces, opts.Samples, opts.Steps)
	traces := modelreplay.Quint(t).Run(t, opts)
	if len(traces) != opts.Traces {
		t.Fatalf("read %d traces, want %d", len(traces), opts.Traces)
	}
	for _, trace := range traces {
		if !t.Run(trace.Name, func(t *testing.T) {
			var lock fixturelock.Lock
			modelreplay.Replay(t, trace, func(state modelreplay.State) error {
				return compareStep(&lock, state)
			})
		}) {
			return
		}
	}
}

func compareStep(lock *fixturelock.Lock, state modelreplay.State) error {
	switch state.Action {
	case "init":
		*lock = fixturelock.Lock{}
	case "acquire", "release":
		pick, ok := state.NondetPicks["c"].(modelreplay.Variant)
		client, stringPick := pick.Value.(string)
		if !ok || pick.Tag != "Some" || !stringPick || !slices.Contains(clients, client) {
			return fmt.Errorf("expected a client in nondeterministic pick c, got %v", state.NondetPicks["c"])
		}
		if !call(lock, state.Action, client) {
			return fmt.Errorf("model took %s(%q), but Go refused it", state.Action, client)
		}
	default:
		return fmt.Errorf("unrecognized fixture action %q", state.Action)
	}

	want, ok := state.Vars["holders"].(modelreplay.Set)
	if !ok {
		return fmt.Errorf("expected an ITF set for holders, got %v", state.Vars["holders"])
	}
	holder, held := lock.Holder()
	if (!held && len(want) != 0) || (held && (len(want) != 1 || want[0] != holder)) {
		return fmt.Errorf("Go holder %q (held=%t), model holders %v", holder, held, want)
	}

	// The trace only takes enabled actions. Probe the refused actions on copies so a
	// Go lock that accepts more actions than the model also disagrees.
	for _, client := range clients {
		for _, action := range []string{"acquire", "release"} {
			if (action == "acquire" && len(want) == 0) || (action == "release" && len(want) == 1 && want[0] == client) {
				continue
			}
			probe := *lock
			if call(&probe, action, client) {
				return fmt.Errorf("model refuses %s(%q), but Go accepted it", action, client)
			}
			if got, occupied := probe.Holder(); got != holder || occupied != held {
				return fmt.Errorf("Go changed its holder while refusing %s(%q)", action, client)
			}
		}
	}
	return nil
}

func call(lock *fixturelock.Lock, action, client string) bool {
	if action == "acquire" {
		return lock.Acquire(client)
	}
	return lock.Release(client)
}

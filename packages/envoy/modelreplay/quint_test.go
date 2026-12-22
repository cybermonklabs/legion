package modelreplay

import (
	"fmt"
	"math/big"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

func TestFindQuintRefusesVersionNotPinnedInYAML(t *testing.T) {
	// Not parallel: it replaces PATH and QUINT_VERSION for the whole process (t.Setenv below).
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	pinned, _, err := readQuintPins(filepath.Join(root, pinsPath))
	if err != nil {
		t.Fatal(err)
	}
	actual := "99.1.2"
	if actual == pinned {
		actual = "99.1.3"
	}

	bin := t.TempDir()
	binary := filepath.Join(bin, "quint")
	if err := testexec.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' '"+actual+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("QUINT_VERSION", actual)

	_, err = findQuint(t.Context())
	if err == nil || !strings.Contains(err.Error(), `--version gave "`+actual+`", want pinned Quint `+pinned) {
		t.Fatalf("findQuint with QUINT_VERSION=%s: %v; want a mismatch naming %s and %s", actual, err, actual, pinned)
	}
}

func TestQuintRunReplaysCounter(t *testing.T) {
	t.Parallel()
	traces := Quint(t).Run(t, RunOptions{
		Main: "packages/envoy/modelreplay/testdata/counter.qnt",
		Seed: "0x1234", Traces: 2, Samples: 2, Steps: 4,
	})
	for _, trace := range traces {
		t.Run(trace.Name, func(t *testing.T) {
			if len(trace.States) < 2 {
				t.Fatal("trace did not exercise a counter step")
			}
			var count int64
			Replay(t, trace, func(state State) error {
				switch state.Action {
				case "init":
					count = 0
				case "step":
					pick, _ := state.NondetPicks["delta"].(Variant)
					delta, ok := pick.Value.(*big.Int)
					if pick.Tag != "Some" || !ok || !delta.IsInt64() {
						return fmt.Errorf("expected an integer delta pick, got %v", state.NondetPicks["delta"])
					}
					count += delta.Int64()
				default:
					return fmt.Errorf("unexpected action %q", state.Action)
				}
				want, ok := state.Vars["count"].(*big.Int)
				if !ok || !want.IsInt64() || count != want.Int64() {
					return fmt.Errorf("Go counter = %d, Quint counter = %v", count, state.Vars["count"])
				}
				return nil
			})
		})
	}
}

func TestQuintRunReturnsInvariantCounterexample(t *testing.T) {
	// Both runs use the same cache and otherwise identical options. The first
	// is the control: without the invariant the counter takes all four steps.
	t.Setenv(TraceCacheEnv, t.TempDir())
	q := Quint(t)
	opts := RunOptions{
		Main: "packages/envoy/modelreplay/testdata/counter.qnt",
		Seed: "0x1234", Traces: 1, Samples: 1, Steps: 4,
	}
	control := q.Run(t, opts)
	if len(control) != 1 || len(control[0].States) != 5 {
		t.Fatalf("unconstrained counter: want one trace with init and four steps, got %+v", control)
	}
	opts.Invariant = "count == 0"
	witness := q.Run(t, opts)
	if len(witness) != 1 || len(witness[0].States) != 2 {
		t.Fatalf("count == 0: want the two-state counterexample, got %+v", witness)
	}
	last := witness[0].States[1]
	if count, ok := last.Vars["count"].(*big.Int); last.Action != "step" || !ok || count.Sign() <= 0 {
		t.Fatalf("counterexample did not violate count == 0: %+v", last)
	}
}

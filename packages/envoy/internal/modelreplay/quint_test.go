package modelreplay

import (
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindQuintUsesInstallerVersion(t *testing.T) {
	const actual = "99.1.2"
	const other = "99.3.4"
	const evaluatorVersion = "99.5.6"

	bin := t.TempDir()
	binary := filepath.Join(bin, "quint")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' '"+actual+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("QUINT_VERSION", other)
	home := t.TempDir()
	evaluatorDir := filepath.Join(home, "rust-evaluator-v"+evaluatorVersion)
	if err := os.Mkdir(evaluatorDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evaluatorDir, "quint_evaluator"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUINT_HOME", home)
	t.Setenv("QUINT_EVALUATOR_VERSION", evaluatorVersion)

	_, err := findQuint(t.Context())
	if err == nil || !strings.Contains(err.Error(), `--version gave "`+actual+`", want pinned Quint `+other) {
		t.Fatalf("findQuint with QUINT_VERSION=%s: %v; want a mismatch naming %s and %s", other, err, actual, other)
	}

	t.Setenv("QUINT_VERSION", actual)
	runner, err := findQuint(t.Context())
	if err != nil {
		t.Fatalf("findQuint with QUINT_VERSION=%s: %v", actual, err)
	}
	if runner.binary != binary || runner.home != home {
		t.Fatalf("findQuint returned binary %q and home %q; want %q and %q", runner.binary, runner.home, binary, home)
	}
}

func TestQuintRunReplaysCounter(t *testing.T) {
	traces := Quint(t).Run(t, RunOptions{
		Main: "packages/envoy/internal/modelreplay/testdata/counter.qnt",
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

package modelreplay

import (
	"fmt"
	"math/big"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

func TestFindQuintReadsDeclaredRows(t *testing.T) {
	dir := t.TempDir()
	row := filepath.Join(dir, "quint-row")
	evaluator := filepath.Join(dir, "evaluator-row")
	binary := filepath.Join(dir, "quint")
	writeProgram(t, binary, "#!/bin/sh\nprintf '9.8.7\\n'\n")
	home := t.TempDir()
	writeProgram(t, filepath.Join(home, "rust-evaluator-v6.5.4", "quint_evaluator"), "#!/bin/sh\nexit 0\n")
	for _, input := range []struct{ path, text string }{
		{row, "quint 9.8.7 digest\n"},
		{evaluator, "quint-evaluator 6.5.4 digest\n"},
	} {
		if err := testexec.WriteFile(input.path, []byte(input.text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	t.Setenv("QUINT_HOME", home)
	t.Setenv("QUINT_ROW", row)
	t.Setenv("QUINT_EVALUATOR_ROW", evaluator)
	got, err := findQuint(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.version != "9.8.7" || got.evaluator != "6.5.4" {
		t.Fatalf("got pins %s and %s, want the declared rows", got.version, got.evaluator)
	}
}

func TestFindQuintRefusesVersionNotPinnedInTheDeclaredRow(t *testing.T) {
	// Not parallel: it replaces PATH and QUINT_VERSION for the whole process (t.Setenv below).
	pinned, _, err := readQuintPins()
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

package runner

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

func TestQuintScriptedTestBackendDoesNotChangeSearchBackends(t *testing.T) {
	for _, tc := range []struct{ setting, backend, verbosity, label string }{
		{"", "rust", "3", "quint 0.35.0 / rust-evaluator 0.8.0"},
		{"rust", "rust", "3", "quint 0.35.0 / rust-evaluator 0.8.0"},
		// Quint 0.35.0's TypeScript evaluator crashes at --verbosity=3.
		{"typescript", "typescript", "2", "quint 0.35.0 / typescript"},
	} {
		name := tc.setting
		if name == "" {
			name = "default"
		}
		t.Run(name, func(t *testing.T) {
			s, m := searchFixture(t)
			if tc.setting != "" {
				data, _ := json.Marshal(map[string]string{"TestBackend": tc.setting})
				if err := json.Unmarshal(data, &m.Quint); err != nil {
					t.Fatal(err)
				}
			}
			m.Quint.Tests = []string{"model.qnt"}
			var called []string
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				if isTLC(c) {
					called = append(called, "tlc")
					return checker.Output{Text: tlcOK}
				}
				called = append(called, c.Args[1])
				switch c.Args[1] {
				case "test":
					if !slices.Contains(c.Args, "--backend="+tc.backend) {
						t.Errorf("test args=%v, want backend %s", c.Args, tc.backend)
					}
					if !slices.Contains(c.Args, "--verbosity="+tc.verbosity) {
						t.Errorf("test args=%v, want verbosity %s", c.Args, tc.verbosity)
					}
					return checker.Output{Text: "1 passing (2ms)\n"}
				case "run":
					if !slices.Contains(c.Args, "--backend=rust") {
						t.Errorf("simulation changed evaluator: %v", c.Args)
					}
					return checker.Output{Text: simOK}
				case "compile":
					if !slices.Contains(c.Args, "--target=tlaplus") {
						t.Errorf("exhaustive search changed backend: %v", c.Args)
					}
					return checker.Output{Text: transpiled}
				}
				t.Errorf("unexpected command: %v", c.Args)
				return checker.Output{Problem: "unexpected command"}
			}
			s.model(t.Context(), selected(*m, "test", "simulate", "exhaustive"), nil)
			// The stages run side by side, so only the transpile's place before TLC is fixed.
			sorted := slices.Sorted(slices.Values(called))
			if !slices.Equal(sorted, []string{"compile", "run", "test", "tlc"}) || slices.Index(called, "compile") > slices.Index(called, "tlc") || len(s.results.Rows) != 3 {
				t.Fatalf("called=%v rows=%+v", called, s.results.Rows)
			}
			for i, row := range s.results.Rows {
				if row.Verdict.Status != verdict.Pass {
					t.Fatal(row)
				}
				switch i {
				case 0:
					if row.Stage != "test" || row.Backend != tc.label {
						t.Fatal(row)
					}
				case 1:
					if row.Backend != "quint 0.35.0 / rust-evaluator 0.8.0" {
						t.Fatal(row)
					}
				case 2:
					if !strings.Contains(row.Backend, "TLC (Apalache ") {
						t.Fatal(row)
					}
				}
			}
			line := s.results.Rows[0].Line()
			if !strings.Contains(line, "backend="+tc.label) {
				t.Fatal(line)
			}
		})
	}
}

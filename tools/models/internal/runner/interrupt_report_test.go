package runner

import (
	"context"
	"io"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
)

// An interrupt that stops the TLC run of a hold invariant leaves that property
// undecided: the report must not end it with pass on the simulation alone,
// since a run that ends with no result is never a pass.
func TestInterruptedTLCRunEndsNoPropertyWithPass(t *testing.T) {
	s, m := searchFixture(t)
	t.Setenv("MODELS_JAVA", "1")
	s.env["APALACHE_VERSION"], s.env["JAVA_HOME"] = "0.62.4", "/jre"
	s.Tools = func(context.Context, string, bool, io.Writer) (map[string]string, error) { return s.env, nil }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	verified := false
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		switch {
		case isTranspile(c):
			return checker.Output{Text: transpiled}
		case c.Args[1] == "run":
			return checker.Output{Text: simOK}
		case isTLC(c):
			verified = true
			cancel()
			return checker.Output{Code: -1, Problem: "interrupted"}
		}
		t.Fatalf("unexpected checker: %v", c.Args)
		return checker.Output{}
	}
	path := filepath.Join(s.work, "report.jsonl")
	status, err := s.Run(ctx, []selection.Model{selected(*m, "simulate", "exhaustive")}, Options{Depth: "ci", Report: path})
	if status != 1 || err != nil || !verified {
		t.Fatalf("status=%d, err=%v, TLC started=%v", status, err, verified)
	}
	for _, e := range reportEvents(t, path) {
		if e.Package == "models:fixture" && e.Test != "" && e.Action == "pass" {
			t.Errorf("property %s ends with pass, but its TLC run was interrupted", e.Test)
		}
	}
}

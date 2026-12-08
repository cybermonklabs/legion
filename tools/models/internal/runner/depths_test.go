package runner

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
)

func TestDepthFilterOmitsPropertyItsFaultAndMissingResult(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = append(m.Properties, manifest.Property{Name: "ciOnly", Kind: "hold", Depths: []string{"ci"}})
	m.Faults = []manifest.Fault{{Name: "ci-fault", Violates: "ciOnly"}}
	m.Depths["deep"] = m.Depths["ci"]
	s.options.Depth = "deep"
	models, err := selection.Select(t.Context(), s.Root, []manifest.Model{*m}, selection.Options{All: true, Depth: "deep", Stages: []string{"exhaustive"}, Jobs: 1}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	s.results.Models = models
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if strings.Contains(strings.Join(c.Args, " "), "ciOnly") {
			t.Fatal(c.Args)
		}
		if isTranspile(c) {
			return checker.Output{Text: transpiled}
		}
		if isTLC(c) && strings.Contains(tlcCheckOf(t, c), "ciOnly") {
			t.Error(tlcCheckOf(t, c))
		}
		return checker.Output{Text: tlcOK}
	}
	s.model(t.Context(), models[0], nil)
	if len(s.results.Rows) != 1 || s.results.Rows[0].Property != "mutex" || s.results.ExitCode() != 0 {
		t.Fatal(s.results.Rows)
	}
	if summary := s.results.Summary(); strings.Contains(summary, "ciOnly") || strings.Contains(summary, "ci-fault") || !strings.Contains(summary, "All selected checks passed.") {
		t.Fatal(summary)
	}
}

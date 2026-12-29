package registry_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/check"
	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
)

type formatComparison struct {
	Base     string   `json:"base"`
	Head     string   `json:"head"`
	Maps     []string `json:"maps"`
	Problems []string `json:"problems"`
}

func writeFormatReport(t *testing.T, out string) {
	t.Helper()
	path := runfile(t, "LEGION_REGISTRY_COMPARISON")
	data := readDeclared(t, path)
	report := []formatComparison{}
	ctx := t.Context()
	var r *gitx.Repo
	if data.ObjectFormat != "" {
		setupMoveTools(t, runfile(t, "LEGION_REGISTRY_MODULES"))
		sealedBazel(t)
		ctx = withDeclaredTypeScript(t)
		r = loadTrees(t, filepath.Dir(path), data.ObjectFormat)
	}
	for _, entry := range data.Entries {
		compared, err := compareDeclared(ctx, r, []comparison{entry}, registryFormatTarget)
		differences, failures := splitProblems(append(compared.Problems, err))
		for _, failure := range failures {
			var formatted strings.Builder
			refuse.Print(&formatted, failure)
			t.Error(formatted.String())
		}
		report = append(report, formatComparison{Base: entry.Base, Head: entry.Head, Maps: compared.Moves, Problems: differences})
	}
	if t.Failed() {
		return
	}
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func splitProblems(problems []error) (differences []string, failures []error) {
	for _, problem := range problems {
		var mismatch *check.RegenerationMismatch
		switch {
		case problem == nil:
		case errors.As(problem, &mismatch):
			differences = append(differences, problem.Error())
		default:
			failures = append(failures, problem)
		}
	}
	return differences, failures
}

func TestFormatReportHoldsDifferencesAlone(t *testing.T) {
	mismatch := fmt.Errorf("registry entry: %w", &check.RegenerationMismatch{})
	refusal := fmt.Errorf("registry entry: %w", &refuse.Refusal{Kind: "splitter-failed", Subject: "a.md", Reason: "the splitter was killed"})
	crash := errors.New("bazel_format: bazel run: signal: killed")
	differences, failures := splitProblems([]error{mismatch, nil, refusal, crash})
	if !slices.Equal(differences, []string{mismatch.Error()}) || !slices.Equal(failures, []error{refusal, crash}) {
		t.Fatalf("report = %q, and the action fails on %v; want the mismatch alone in the report", differences, failures)
	}
}

func checkFormatReport(t *testing.T, r *gitx.Repo, data declaredComparison) {
	t.Helper()
	var want []formatComparison
	var maps []string
	for _, entry := range data.Entries {
		moves, err := addedMoves(t.Context(), r, entry)
		if err != nil {
			failRegistry(t, err)
		}
		expected := formatComparison{Base: entry.Base, Head: entry.Head}
		for _, move := range moves {
			if registryTargetOf(move.Manifest) == registryFormatTarget {
				expected.Maps = append(expected.Maps, move.ID)
			}
		}
		want = append(want, expected)
		maps = append(maps, expected.Maps...)
	}
	raw, err := os.ReadFile(runfile(t, "LEGION_REGISTRY_FORMAT_REPORT"))
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range formatReportProblems(raw, want) {
		t.Error(problem)
	}
	t.Logf("%s checked registry maps [%s] in %d %s comparisons of the report", registryFormatTarget, strings.Join(maps, " "), len(want), data.Mode)
}

func formatReportProblems(raw []byte, want []formatComparison) []error {
	var report []formatComparison
	if err := json.Unmarshal(raw, &report); err != nil {
		return []error{fmt.Errorf("read the report of the bazel_format comparisons: %w", err)}
	}
	if len(report) != len(want) {
		return []error{fmt.Errorf("the report holds %d comparisons, and this test's inputs hold %d", len(report), len(want))}
	}
	var problems []error
	for i, got := range report {
		if got.Base != want[i].Base || got.Head != want[i].Head {
			problems = append(problems, fmt.Errorf("the report compares %q against %q, and this test's inputs are %q against %q", got.Head, got.Base, want[i].Head, want[i].Base))
			continue
		}
		for _, id := range want[i].Maps {
			if !slices.Contains(got.Maps, id) {
				problems = append(problems, fmt.Errorf("map %s sets bazel_format, and the report of %s against %s does not hold it", id, got.Head, got.Base))
			}
		}
		for _, id := range got.Maps {
			if !slices.Contains(want[i].Maps, id) {
				problems = append(problems, fmt.Errorf("the report of %s against %s holds map %s, which this test's inputs do not add with bazel_format", got.Head, got.Base, id))
			}
		}
		for _, problem := range got.Problems {
			problems = append(problems, errors.New(problem))
		}
	}
	return problems
}

func TestRegistryFormatReport(t *testing.T) {
	const id, other = "20261228120000-root-module", "20261228130000-clock"
	compared := func(base, head string, problems []string, maps ...string) []formatComparison {
		return []formatComparison{{Base: base, Head: head, Maps: maps, Problems: problems}}
	}
	want := compared("base", "head", nil, id)
	for _, tc := range []struct {
		name     string
		report   any
		want     []formatComparison
		problems []string
	}{
		{"a map that regenerates", want, want, nil},
		{"a head with no such map", compared("", "", nil), compared("", "", nil), nil},
		{"a map that does not regenerate", compared("base", "head", []string{`"a/BUILD.bazel": the head differs from what the map makes of the merge base`}, id), want, []string{"a/BUILD.bazel"}},
		{"an empty report", []formatComparison{}, want, []string{"holds 0 comparisons"}},
		{"another base", compared("older", "head", nil, id), want, []string{`"older"`}},
		{"another head", compared("base", "other", nil, id), want, []string{`"other"`}},
		{"a report without the map", compared("base", "head", nil), want, []string{id}},
		{"a report of another map", compared("base", "head", nil, id, other), want, []string{other}},
		{"a later comparison whose map does not regenerate", append(compared("base", "head", nil, id), compared("head", "next", []string{`"b/BUILD.bazel": the head differs from what the map makes of the merge base`}, other)...), append(compared("base", "head", nil, id), compared("head", "next", nil, other)...), []string{"b/BUILD.bazel"}},
		{"no report", "text", want, []string{"read the report"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.report)
			if err != nil {
				t.Fatal(err)
			}
			got := formatReportProblems(raw, tc.want)
			if len(got) != len(tc.problems) {
				t.Fatalf("problems %v; want %d", got, len(tc.problems))
			}
			for i, problem := range tc.problems {
				if !strings.Contains(got[i].Error(), problem) {
					t.Errorf("problem %d = %v; want it to name %s", i+1, got[i], problem)
				}
			}
		})
	}
}

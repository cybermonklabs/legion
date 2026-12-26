package contractsource

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestSummaryRejectsChangedIdentitiesAndOmittedExecution(t *testing.T) {
	program := thinProgram(t)
	manifest, err := Analyze(program)
	if err != nil {
		t.Fatal(err)
	}
	coverage, err := ExpectedCoverage(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := SealSummary(&manifest, &coverage); err != nil {
		t.Fatal(err)
	}
	if err := VerifySummary(manifest, coverage); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"source", "build", "api", "analyzer", "accounting", "summary"} {
		t.Run(field, func(t *testing.T) {
			encoded, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			var changed Manifest
			if err := json.Unmarshal(encoded, &changed); err != nil {
				t.Fatal(err)
			}
			switch field {
			case "source":
				changed.Inputs.SourceDigest = strings.Repeat("f", 64)
			case "build":
				changed.Inputs.Build.GOARCH = "arm64"
			case "api":
				changed.API = "other"
			case "analyzer":
				changed.Inputs.Analyzer = "other"
			case "accounting":
				changed.Accounting = slices.Delete(changed.Accounting, 0, 1)
			case "summary":
				changed.Unknown = append(changed.Unknown, "changed")
			}
			if err := VerifySummary(changed, coverage); err == nil {
				t.Fatal("changed summary accepted")
			}
		})
	}
	t.Run("omitted SQL execution with a recomputed digest", func(t *testing.T) {
		changed := manifest
		changed.Sites = nil
		changed.Executions = nil
		expected := coverage
		if err := SealSummary(&changed, &expected); err == nil {
			t.Fatal("independent typed account did not reject a missing SQL execution")
		}
	})
	t.Run("omitted SQL package with a recomputed digest", func(t *testing.T) {
		changed := manifest
		changed.Sites, changed.Executions, changed.Packages = nil, nil, nil
		expected := coverage
		if err := SealSummary(&changed, &expected); err == nil {
			t.Fatal("summary-selected scope hid its own SQL execution")
		}
	})
}

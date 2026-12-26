package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

func TestHistoricalComparisonBinding(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":  "module example.com/comparisonbinding\n\ngo 1.27\n",
		"main.go": "package main\nfunc main() {}\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const revision = "0123456789abcdef0123456789abcdef01234567"
	inputs, err := contractsource.ComputeInputs(root, revision, contractsource.BuildSelection{
		GOOS: "linux", GOARCH: "amd64", Patterns: []string{"."},
	})
	if err != nil {
		t.Fatal(err)
	}
	program, err := contractsource.Load(context.Background(), root, inputs, ".")
	if err != nil {
		t.Fatal(err)
	}
	summary, err := contractsource.Analyze(program)
	if err != nil {
		t.Fatal(err)
	}
	coverage, err := contractsource.ExpectedCoverage(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := contractsource.SealSummary(&summary, &coverage); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	summaryPath, coveragePath := filepath.Join(out, "summary.json"), filepath.Join(out, "coverage.json")
	for name, value := range map[string]any{summaryPath: summary, coveragePath: coverage} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bindingPath := filepath.Join(out, "binding.json")
	writeBinding := func(role string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run([]string{
			"--bind-comparison", "--comparison-role", role,
			"--source-root", root, "--revision", revision,
			"--summary-out", summaryPath, "--coverage-out", coveragePath,
			"--binding-out", bindingPath,
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("bind comparison exited %d: %s%s", code, &stdout, &stderr)
		}
	}
	writeBinding("previous-release")
	var binding map[string]any
	data, err := os.ReadFile(bindingPath)
	if err != nil || json.Unmarshal(data, &binding) != nil {
		t.Fatalf("read binding: %v", err)
	}
	if binding["role"] != "previous-release" || binding["revision"] != revision || binding["source_digest"] != inputs.SourceDigest {
		t.Fatalf("binding does not identify source and role: %v", binding)
	}
	for _, row := range []struct {
		name, role, revision string
		mutate               func(map[string]any)
	}{
		{"same source in pinned role", "previous-release", revision, nil},
		{"wrong comparison role", "base", revision, nil},
		{"wrong revision", "previous-release", strings.Repeat("a", 40), nil},
		{"missing role", "previous-release", revision, func(value map[string]any) { delete(value, "role") }},
		{"wrong source digest", "previous-release", revision, func(value map[string]any) { value["source_digest"] = strings.Repeat("f", 64) }},
		{"wrong summary bytes", "previous-release", revision, func(value map[string]any) { value["summary_sha256"] = strings.Repeat("f", 64) }},
		{"wrong coverage bytes", "previous-release", revision, func(value map[string]any) { value["coverage_sha256"] = strings.Repeat("f", 64) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			var value map[string]any
			if err := json.Unmarshal(data, &value); err != nil {
				t.Fatal(err)
			}
			if row.mutate != nil {
				row.mutate(value)
			}
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(bindingPath, encoded, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = readSource(summaryPath, coveragePath, row.revision, os.DirFS(root), bindingPath, row.role)
			if wantRefusal := row.name != "same source in pinned role"; (err != nil) != wantRefusal {
				t.Fatalf("readSource error=%v; want refusal=%t", err, wantRefusal)
			}
		})
	}
	writeBinding("base")
	if _, err := readSource(summaryPath, coveragePath, revision, os.DirFS(root), bindingPath, "base"); err != nil {
		t.Fatalf("equal source bytes cannot establish both independently bound roles: %v", err)
	}
	if _, err := readSource(summaryPath, coveragePath, revision, os.DirFS(root), "", "base"); err == nil {
		t.Fatal("missing binding authorized comparison")
	}
}

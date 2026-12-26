package contractsource

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestAnalyzeDatabaseFreeRuntimeHasNoSQLUnknown(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod": "module example.com/databasefree\n\ngo 1.27\n",
		"main.go": "package main\nimport \"fmt\"\nfunc main() { fmt.Println(\"hello\") }\n",
	})
	program := semanticProgram(t, root)
	manifest, err := Analyze(program)
	if err != nil { t.Fatal(err) }
	if len(manifest.Unknown) != 0 || len(manifest.Sites) != 0 {
		t.Fatalf("database-free source invented execution obligations: sites=%+v unknown=%v", manifest.Sites, manifest.Unknown)
	}
}

func TestSummaryCoverageRejectsEmptyDependencyOmission(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod": "module example.com/emptydependency\n\ngo 1.27\n",
		"main.go": "package main\nfunc main() {}\n",
	})
	program := semanticProgram(t, root)
	manifest, err := Analyze(program)
	if err != nil { t.Fatal(err) }
	coverage, err := ExpectedCoverage(program)
	if err != nil { t.Fatal(err) }
	if err := VerifySummary(manifest, coverage); err != nil { t.Fatal(err) }
	if len(manifest.Accounting) == 0 { t.Fatal("fixture has no independent coverage entries") }
	manifest.Accounting = slices.Delete(manifest.Accounting, 0, 1)
	if err := VerifySummary(manifest, coverage); err == nil || !strings.Contains(err.Error(), "coverage") {
		t.Fatalf("empty-dependency inventory omission accepted: %v", err)
	}
}

func TestSQLDependencyUnionsKeepTargetColumns(t *testing.T) {
	for _, row := range []struct { query string; column string; all bool }{
		{"select id from entries", "id", false},
		{"select label from entries join other using(id)", "label", false},
		{"select e from entries e", "", true},
		{"select e.* from entries e", "", true},
	} {
		dependencies, unknown := sqlDependencies(row.query)
		if len(unknown) != 0 || !slices.ContainsFunc(dependencies, func(d Dependency) bool {
			return d.Table == "entries" && (d.AllColumns == row.all) && (row.column == "" || slices.Contains(d.Columns, row.column))
		}) { t.Fatalf("query %q dependencies=%+v unknown=%v", row.query, dependencies, unknown) }
	}
}

func semanticProgram(t *testing.T, root string) *Program {
	t.Helper()
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil { t.Fatal(err) }
	program, err := Load(context.Background(), root, inputs, "./...")
	if err != nil { t.Fatal(err) }
	return program
}

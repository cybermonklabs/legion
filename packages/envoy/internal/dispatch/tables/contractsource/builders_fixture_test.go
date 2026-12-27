package contractsource_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
)

type actualBuilderSpan struct {
	File         string `json:"file"`
	Source       string `json:"source"`
	First        int    `json:"first"`
	Last         int    `json:"last"`
	SHA256       string `json:"sha256"`
	SourceSHA256 string `json:"source_sha256"`
}

type actualBuilderManifest struct {
	Revision    string              `json:"revision"`
	SourceState string              `json:"source_state"`
	Heads       []actualBuilderSpan `json:"heads"`
}

type actualBuilderAnalysis struct {
	root     string
	artifact contractsource.Artifact
}

func readActualBuilderManifest(t *testing.T) actualBuilderManifest {
	t.Helper()
	var manifest actualBuilderManifest
	data, err := os.ReadFile(filepath.Join("testdata", "builders", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Revision == "" || manifest.SourceState == "" || len(manifest.Heads) == 0 {
		t.Fatalf("builder source manifest is incomplete: %+v", manifest)
	}
	return manifest
}

func readActualBuilderSpan(span actualBuilderSpan) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join("testdata", "builders", filepath.FromSlash(span.File)))
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != span.SHA256 || span.First <= 0 || span.Last < span.First || len(span.SourceSHA256) != 64 {
		return nil, fmt.Errorf("invalid source span %s:%d-%d", span.Source, span.First, span.Last)
	}
	if bytes.Count(data, []byte{'\n'}) != span.Last-span.First+1 {
		return nil, fmt.Errorf("source line span differs for %s", span.File)
	}
	return data, nil
}

func assembleActualHeadsSource(t *testing.T, manifest actualBuilderManifest) string {
	t.Helper()
	var source strings.Builder
	source.WriteString("package builders\n\nimport (\n\t\"fmt\"\n\t\"slices\"\n\t\"strconv\"\n\t\"strings\"\n)\n\n")
	for _, span := range manifest.Heads {
		data, err := readActualBuilderSpan(span)
		if err != nil {
			t.Fatal(err)
		}
		source.Write(data)
		source.WriteByte('\n')
	}
	return source.String()
}

func loadActualBuilderModule(t *testing.T, revision string, files map[string][]byte) actualBuilderAnalysis {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join("testdata", "builders", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), data, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(root, name), data, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	program, err := contractsource.Load(context.Background(), root, revision, contractsource.BuildSelection{
		GOOS: "linux", GOARCH: "amd64", Patterns: []string{"."},
	})
	if err != nil {
		t.Fatal(err)
	}
	return analyzeProgram(t, program)
}

func analyzeProgram(t *testing.T, program *contractsource.Program) actualBuilderAnalysis {
	t.Helper()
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
	return actualBuilderAnalysis{root: program.Root, artifact: contractsource.Artifact{Summary: summary, Coverage: coverage}}
}

func readBack(t *testing.T, analysis actualBuilderAnalysis, revision string) contractsource.Artifact {
	t.Helper()
	out := t.TempDir()
	for name, value := range map[string]any{"summary.json": analysis.artifact.Summary, "coverage.json": analysis.artifact.Coverage} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, name), data, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	artifact, err := contractsource.ReadArtifact(filepath.Join(out, "summary.json"), filepath.Join(out, "coverage.json"), revision, os.DirFS(analysis.root))
	if err != nil {
		t.Fatal(err)
	}
	return artifact
}

func readBuilderFixtureFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "builders", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func checkActualBuilderChange(result actualBuilderAnalysis, change contractstore.Change) ([]string, error) {
	columns := map[string]contractstore.Column{change.Column: {Number: 1, Type: "bigint"}}
	snapshot := contractstore.Snapshot{Tables: map[string]contractstore.Table{change.Table: {OID: 1, Columns: columns}}}
	report := contractstore.Report{Base: snapshot, Migrations: []contractstore.MigrationChanges{{
		Migration: "20261229000001_contract.up.sql", Changes: []contractstore.Change{change},
	}}}
	source := &contractstore.Source{Artifact: result.artifact, Files: os.DirFS(result.root)}
	return contractstore.CheckReport(report, snapshot, source, source)
}

func TestActualBuildersSourceSpans(t *testing.T) {
	manifest := readActualBuilderManifest(t)
	for _, span := range manifest.Heads {
		data, err := readActualBuilderSpan(span)
		if err != nil {
			t.Error(err)
			continue
		}
		if _, err := parser.ParseFile(token.NewFileSet(), span.File, append([]byte("package fixture\n"), data...), 0); err != nil {
			t.Errorf("source span is not a complete declaration group: %s: %v", span.File, err)
		}
	}
}

func TestActualBuildersAnsweredHeads(t *testing.T) {
	manifest := readActualBuilderManifest(t)
	result := loadActualBuilderModule(t, manifest.Revision, map[string][]byte{
		"builders.go":    []byte(assembleActualHeadsSource(t, manifest)),
		"entrypoints.go": readBuilderFixtureFile(t, "entrypoints.go.txt"),
	})

	t.Run("coverage", func(t *testing.T) {
		summary := result.artifact.Summary
		if len(summary.Unknown) != 0 {
			t.Errorf("execution coverage remains unresolved: %v", summary.Unknown)
		}
		want := map[string]bool{"readNewest": false, "readStored": false}
		for _, site := range summary.Sites {
			name := site.Key.Declaration.Name
			if _, exists := want[name]; !exists || site.Location.File != "entrypoints.go" || site.Key.Target.Package != "github.com/jackc/pgx/v5" || site.Key.Target.Name != "QueryRow" {
				t.Errorf("execution outside the explicit real-pgx entrypoints: %+v", site)
				continue
			}
			if want[name] {
				t.Errorf("duplicate execution site for %s", name)
			}
			want[name] = true
			if len(site.Unknown) != 0 {
				t.Errorf("authentic builder %s remains unresolved: %v", name, site.Unknown)
			}
			if len(site.Statements) == 0 && len(site.Dependencies) == 0 && len(site.Composed) == 0 {
				t.Errorf("authentic builder %s has no SQL dependency evidence", name)
			}
		}
		if len(summary.Sites) != len(want) {
			t.Errorf("execution count = %d, want %d", len(summary.Sites), len(want))
		}
		for name, found := range want {
			if !found {
				t.Errorf("missing authentic builder execution %s", name)
			}
		}
		var executions int
		for _, entry := range result.artifact.Coverage.Entries {
			if entry.Execution != nil && entry.Key.Package == "example.com/actualbuilders" {
				executions++
			}
		}
		if executions != len(want) {
			t.Errorf("independent compiler execution coverage = %d, want %d", executions, len(want))
		}
	})

	t.Run("whole_row_refusal", func(t *testing.T) {
		change := contractstore.Change{Table: "pull_request_heads", Column: "ci_head_version", Kind: "dropped"}
		refused, err := checkActualBuilderChange(result, change)
		if err != nil || len(refused) == 0 {
			t.Fatalf("spelled.* whole-row use must refuse %s without unresolved fallback: refused=%v err=%v", change.Target(), refused, err)
		}
		for _, message := range refused {
			if !strings.Contains(message, "entrypoints.go") || !strings.Contains(message, "pull_request_heads.ci_head_version") {
				t.Errorf("refusal lost source or target: %s", message)
			}
		}
	})

	t.Run("unrelated_table_admitted", func(t *testing.T) {
		change := contractstore.Change{Table: "unrelated_table", Column: "unused_col", Kind: "dropped"}
		refused, err := checkActualBuilderChange(result, change)
		if err != nil || len(refused) != 0 {
			t.Fatalf("unrelated table contraction refused: refused=%v err=%v", refused, err)
		}
	})
}

func TestActualBuildersArbitraryExecutorRemainsUnknown(t *testing.T) {
	manifest := readActualBuilderManifest(t)
	result := loadActualBuilderModule(t, manifest.Revision, map[string][]byte{
		"builders.go":         []byte(assembleActualHeadsSource(t, manifest)),
		"entrypoints.go":      readBuilderFixtureFile(t, "entrypoints.go.txt"),
		"executor_control.go": readBuilderFixtureFile(t, "executor_control.go.txt"),
	})
	for _, site := range result.artifact.Summary.Sites {
		if site.Key.Declaration.Name != "arbitraryReceiver" {
			continue
		}
		if !strings.Contains(strings.Join(site.Unknown, "; "), "effective SQL receiver implementation is unresolved") {
			t.Fatalf("arbitrary Executor gained positive receiver provenance: %+v", site)
		}
		return
	}
	t.Fatal("arbitrary Executor execution disappeared")
}

func TestActualBuildersUnresolvedIdentifierRefuses(t *testing.T) {
	manifest := readActualBuilderManifest(t)
	base := assembleActualHeadsSource(t, manifest)
	const target = "from public.pull_request_heads spelled"
	if strings.Count(base, target) != 1 {
		t.Fatalf("expected exactly one occurrence of %q in verbatim source", target)
	}
	mutated := strings.Replace(base, target, "from ` + dynamicTable + ` spelled", 1) +
		"\nvar dynamicTable string\nfunc SetDynamicTable(name string) { dynamicTable = name }\n"
	result := loadActualBuilderModule(t, manifest.Revision, map[string][]byte{
		"builders.go":    []byte(mutated),
		"entrypoints.go": readBuilderFixtureFile(t, "entrypoints.go.txt"),
	})
	for _, site := range result.artifact.Summary.Sites {
		if len(site.Unknown) == 0 {
			t.Errorf("unresolved table identifier lost Site.Unknown at %+v", site)
		}
	}
	change := contractstore.Change{Table: "pull_request_heads", Column: "ci_head_version", Kind: "dropped"}
	refused, err := checkActualBuilderChange(result, change)
	if err == nil && len(refused) == 0 {
		t.Fatalf("unresolved table identifier admitted contraction of %s", change.Target())
	}
}

func TestActualBuildersDraftCounterexamples(t *testing.T) {
	manifest := readActualBuilderManifest(t)
	change := contractstore.Change{Table: "entries", Column: "label", Kind: "dropped"}

	for _, tc := range []struct {
		name        string
		source      string
		wantUnknown bool
	}{
		{
			name: "joint_table_and_column",
			source: `package builders

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
)

func choose(flag bool, a, b string) string {
	if flag {
		return a
	}
	return b
}

func run(conn *pgx.Conn, pickCol, pickTable bool) pgx.Row {
	query := fmt.Sprintf("select %s from %s", choose(pickCol, "id", "label"), choose(pickTable, "other", "entries"))
	return conn.QueryRow(context.Background(), query)
}
`,
		},
		{
			name: "optional_with_cte",
			source: `package builders

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
)

func run(conn *pgx.Conn, shadow bool) pgx.Row {
	prefix := ""
	if shadow {
		prefix = "with entries as (select 1 as label) "
	}
	query := fmt.Sprintf("%sselect label from entries", prefix)
	return conn.QueryRow(context.Background(), query)
}
`,
		},
		{
			name:        "known_field_plus_unknown_whole_struct",
			wantUnknown: true,
			source: `package builders

import (
	"context"
	"github.com/jackc/pgx/v5"
)

type queryHolder struct {
	sql string
}

func run(conn *pgx.Conn, external func() queryHolder, override bool) pgx.Row {
	h := queryHolder{sql: "select id from entries"}
	if override {
		h = external()
	}
	return conn.QueryRow(context.Background(), h.sql)
}
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := loadActualBuilderModule(t, manifest.Revision, map[string][]byte{
				"case.go": []byte(tc.source),
			})
			if len(result.artifact.Summary.Sites) != 1 {
				t.Fatalf("execution sites = %d, want 1: %+v", len(result.artifact.Summary.Sites), result.artifact.Summary.Sites)
			}
			site := result.artifact.Summary.Sites[0]
			if tc.wantUnknown {
				if len(site.Unknown) == 0 {
					t.Fatalf("%s dropped monotonic unknown taint: %+v", tc.name, site)
				}
				refused, err := checkActualBuilderChange(result, change)
				if err == nil && len(refused) == 0 {
					t.Fatalf("%s admitted contraction of %s", tc.name, change.Target())
				}
				return
			}
			if len(site.Unknown) != 0 {
				t.Fatalf("%s remains unresolved: %v", tc.name, site.Unknown)
			}
			refused, err := checkActualBuilderChange(result, change)
			if err != nil || len(refused) == 0 {
				t.Fatalf("%s failed to refuse %s via resolved dependencies: refused=%v err=%v", tc.name, change.Target(), refused, err)
			}
		})
	}
}

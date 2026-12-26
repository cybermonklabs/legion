package contractsource_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
)

type partitionFixtureManifest struct {
	Revision string `json:"revision"`
	Source   struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	} `json:"source"`
	Declarations []struct {
		Name             string `json:"name"`
		StartLine        int    `json:"start_line"`
		EndLine          int    `json:"end_line"`
		Fixture          string `json:"fixture"`
		FixtureStartLine int    `json:"fixture_start_line"`
		FixtureEndLine   int    `json:"fixture_end_line"`
		SHA256           string `json:"sha256"`
	} `json:"declarations"`
	Files    map[string]string `json:"files"`
	Variants []struct {
		Name         string `json:"name"`
		Replacements []struct {
			Old string `json:"old"`
			New string `json:"new"`
		} `json:"replacements"`
	} `json:"variants"`
}

type partitionFixture struct {
	root     string
	revision string
	program  *contractsource.Program
	sources  map[string]string
}

func loadPartitionFixture(t *testing.T, selected ...string) partitionFixture {
	t.Helper()
	encoded, err := os.ReadFile("testdata/partition/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest partitionFixtureManifest
	if err := json.Unmarshal(encoded, &manifest); err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte, len(manifest.Files))
	for name, digest := range manifest.Files {
		data, err := os.ReadFile(filepath.Join("testdata/partition", filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != digest {
			t.Fatalf("partition input %s differs from its immutable digest", name)
		}
		files[name] = data
	}
	if len(manifest.Declarations) != 2 {
		t.Fatalf("partition fixture lost a source declaration: %+v", manifest.Declarations)
	}
	for _, declaration := range manifest.Declarations {
		lines := bytes.SplitAfter(files[declaration.Fixture], []byte("\n"))
		if declaration.FixtureStartLine < 1 || declaration.FixtureEndLine > len(lines) ||
			declaration.EndLine-declaration.StartLine != declaration.FixtureEndLine-declaration.FixtureStartLine {
			t.Fatalf("invalid source span for %s", declaration.Name)
		}
		span := bytes.Join(lines[declaration.FixtureStartLine-1:declaration.FixtureEndLine], nil)
		sum := sha256.Sum256(span)
		if hex.EncodeToString(sum[:]) != declaration.SHA256 {
			t.Fatalf("%s is not the verbatim source span %s:%d-%d", declaration.Name, manifest.Source.Path, declaration.StartLine, declaration.EndLine)
		}
	}

	fixture := partitionFixture{root: t.TempDir(), revision: manifest.Revision, sources: map[string]string{}}
	write := func(name string, data []byte) {
		full := filepath.Join(fixture.root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", files["go.mod"])
	write("go.sum", files["go.sum"])
	for _, variant := range manifest.Variants {
		if len(selected) != 0 && !slices.Contains(selected, variant.Name) {
			continue
		}
		source := string(files["baseline/partition.go"])
		for _, replacement := range variant.Replacements {
			if strings.Count(source, replacement.Old) != 1 {
				t.Fatalf("%s mutation does not identify exactly one source span", variant.Name)
			}
			source = strings.Replace(source, replacement.Old, replacement.New, 1)
		}
		fixture.sources[variant.Name] = source
		write(filepath.Join(variant.Name, "partition.go"), []byte(source))
	}
	if os.Getenv("LEGION_GO_PROXY") == "" {
		t.Setenv("GOPROXY", "off")
	}
	inputs, err := contractsource.ComputeInputs(fixture.root, fixture.revision, contractsource.BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	fixture.program, err = contractsource.Load(context.Background(), fixture.root, inputs, inputs.Build.Patterns...)
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

// artifact analyzes, seals and reads back one variant alone, so no other variant's unresolved
// execution can cause or hide its verdict.
func (fixture partitionFixture) artifact(t *testing.T, variant string) (contractsource.Artifact, string) {
	t.Helper()
	source, declared := fixture.sources[variant]
	if !declared {
		t.Fatalf("partition variant %s is not declared", variant)
	}
	inputs, err := contractsource.ComputeInputs(fixture.root, fixture.revision, contractsource.BuildSelection{
		GOOS: "linux", GOARCH: "amd64", Patterns: []string{"./" + variant},
	})
	if err != nil {
		t.Fatal(err)
	}
	program, err := contractsource.SelectProgram(fixture.program, inputs)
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
	output := t.TempDir()
	for _, file := range []struct {
		name  string
		value any
	}{{"summary.json", summary}, {"coverage.json", coverage}} {
		data, err := json.Marshal(file.value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(output, file.name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	artifact, err := contractsource.ReadArtifact(filepath.Join(output, "summary.json"), filepath.Join(output, "coverage.json"), fixture.revision, os.DirFS(fixture.root))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"example.com/freshpartition/" + variant}; !slices.Equal(artifact.Summary.Packages, want) {
		t.Fatalf("artifact covers operational packages %q; want %q alone", artifact.Summary.Packages, want)
	}
	return artifact, source
}

func partitionDependency(t *testing.T, site contractsource.Site, table string, columns ...string) {
	t.Helper()
	for _, dependency := range site.Dependencies {
		if dependency.Table != table {
			continue
		}
		if dependency.AllColumns {
			return
		}
		if slices.ContainsFunc(columns, func(column string) bool { return !slices.Contains(dependency.Columns, column) }) {
			t.Errorf("%s lost a used column of %s: %+v", site.Location.Function, table, site)
		}
		return
	}
	t.Errorf("%s lost dependency on %s: %+v", site.Location.Function, table, site)
}

type partitionRefusal struct{ variant, target, sql, reason string }

func TestActualFreshPartition(t *testing.T) {
	const stale = "SQL relation identifier has no checked same-transaction creation"
	refusals := []partitionRefusal{
		{"remove_creation", "Exec", "with moved as ", stale},
		{"bypass_error_return", "Exec", "with moved as ", stale},
		{"change_child_identifier", "Exec", "with moved as ", stale},
		{"use_before_creation", "Exec", "select project_key from ", stale},
		{"escape_transaction", "Exec", "with moved as ", stale},
		{"other_transaction", "Exec", "with moved as ", stale},
	}
	names := []string{"baseline"}
	for _, refusal := range refusals {
		names = append(names, refusal.variant)
	}
	fixture := loadPartitionFixture(t, names...)
	t.Run("baseline", func(t *testing.T) { partitionFixtureAdmits(t, fixture) })
	runPartitionRefusals(t, fixture, refusals)
}

func TestActualFreshPartitionEscapesAndRewriters(t *testing.T) {
	const (
		stale   = "SQL relation identifier has no checked same-transaction creation"
		literal = "SQL fragment input is unresolved"
	)
	refusals := []partitionRefusal{
		{"arbitrary_executor", "Exec", "with moved as ", "effective SQL receiver"},
		{"escape_before_creation", "Exec", "with moved as ", stale},
		{"capture_before_creation", "Exec", "with moved as ", stale},
		{"boxed_transaction", "Exec", "with moved as ", stale},
		{"escaped_literal", "Exec", " add constraint ", literal},
		{"rewritten_quote", "Exec", " add constraint ", literal},
		{"rewritten_queue", "SendBatch", "SendBatch(", "QueryRewriter"},
	}
	names := make([]string, 0, len(refusals))
	for _, refusal := range refusals {
		names = append(names, refusal.variant)
	}
	fixture := loadPartitionFixture(t, names...)
	runPartitionRefusals(t, fixture, refusals)
}

func runPartitionRefusals(t *testing.T, fixture partitionFixture, refusals []partitionRefusal) {
	for _, refusal := range refusals {
		t.Run(refusal.variant, func(t *testing.T) {
			artifact, source := fixture.artifact(t, refusal.variant)
			if len(artifact.Summary.Unknown) != 0 {
				t.Fatalf("masked by unrelated execution coverage: %v", artifact.Summary.Unknown)
			}
			uses, err := contractstore.ArtifactUses(artifact, []contractstore.Change{{Table: "partition_fixture_unrelated", Kind: "dropped"}})
			if err == nil {
				t.Errorf("authorized a contraction: uses=%+v", uses)
			}
			found := false
			for _, site := range artifact.Summary.Sites {
				if site.Key.Kind != contractsource.InventoryCall || site.Key.Target.Name != refusal.target ||
					!strings.Contains(source[site.Key.Start:site.Key.End], refusal.sql) {
					continue
				}
				found = true
				if !slices.ContainsFunc(site.Unknown, func(reason string) bool { return strings.Contains(reason, refusal.reason) }) {
					t.Errorf("%s:%d is unresolved for %q; want %q%s", site.Location.File, site.Location.Line, site.Unknown, refusal.reason, composedReading([]contractsource.Site{site}))
				}
			}
			if !found {
				t.Errorf("the affected execution is absent: %+v", artifact.Summary.Sites)
			}
		})
	}
}

func partitionFixtureAdmits(t *testing.T, fixture partitionFixture) {
	artifact, source := fixture.artifact(t, "baseline")
	if len(artifact.Summary.Unknown) != 0 {
		t.Fatalf("partition fixture has unresolved execution coverage: %v", artifact.Summary.Unknown)
	}
	roles := map[string]string{"create table ": "create", " add constraint ": "constraint", "with moved as ": "move", " attach partition ": "attach"}
	sites := map[string]contractsource.Site{}
	for _, site := range artifact.Summary.Sites {
		if len(site.Unknown) != 0 {
			t.Errorf("checked fresh-partition sequence is unresolved at %s:%d: %v", site.Location.File, site.Location.Line, site.Unknown)
		}
		if site.Key.Kind != contractsource.InventoryCall || site.Key.Target.Name != "Exec" {
			continue
		}
		for needle, role := range roles {
			if !strings.Contains(source[site.Key.Start:site.Key.End], needle) {
				continue
			}
			if _, duplicate := sites[role]; duplicate {
				t.Fatalf("partition fixture duplicated %s execution", role)
			}
			sites[role] = site
		}
	}
	if len(sites) != 4 {
		t.Fatalf("fresh-partition sequence lost a dynamic execution: %+v", sites)
	}
	partitionDependency(t, sites["create"], "meaning_vectors")
	partitionDependency(t, sites["move"], "meaning_vectors_default", "project_key", "kind", "id", "owner_id", "author_kind", "model", "embedding")
	partitionDependency(t, sites["move"], "meaning_vectors_owner_repairs", "kind", "owner_id")
	partitionDependency(t, sites["attach"], "meaning_vectors")
	for role, site := range sites {
		for _, dependency := range site.Dependencies {
			if !slices.Contains([]string{"meaning_vectors", "meaning_vectors_default", "meaning_vectors_owner_repairs"}, dependency.Table) {
				t.Errorf("%s treated a fresh child, constraint identifier or scalar literal as an old relation: %+v", role, dependency)
			}
		}
	}
	for _, change := range []contractstore.Change{
		{Table: "meaning_vectors", Kind: "dropped"},
		{Table: "meaning_vectors_default", Kind: "dropped"},
		{Table: "meaning_vectors_owner_repairs", Kind: "dropped"},
		{Table: "meaning_vectors", Column: "embedding", Kind: "dropped"},
		{Table: "meaning_vectors_default", Column: "embedding", Kind: "dropped"},
		{Table: "meaning_vectors_owner_repairs", Column: "owner_id", Kind: "dropped"},
	} {
		uses, err := contractstore.ArtifactUses(artifact, []contractstore.Change{change})
		if err != nil || len(uses) == 0 {
			t.Errorf("fresh child lost first-consumer refusal for %s: uses=%+v err=%v", change.Target(), uses, err)
		}
	}
	uses, err := contractstore.ArtifactUses(artifact, []contractstore.Change{{Table: "partition_fixture_unrelated", Kind: "dropped"}})
	if err != nil || len(uses) != 0 {
		t.Errorf("proved fresh partition cannot admit an unrelated contraction: uses=%+v err=%v", uses, err)
	}
}

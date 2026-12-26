package contractsource_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
)

const searchFixtureRoot = "testdata/searchbuilders"
const searchFixturePackage = "github.com/sjawhar/envoy/internal/dispatch/api"
const searchFixtureEntrypoints = "internal/dispatch/api/fixture_entrypoints.go"

var searchFixtureReaders = []struct {
	name, field string
}{
	{"fixtureKeyword", "keyword"},
	{"fixtureKeywordSeveral", "keywordSeveral"},
	{"fixtureKeywordUntil", "keywordUntil"},
	{"fixtureKeywordSeveralUntil", "keywordSeveralUntil"},
	{"fixtureMeaningEvery", "meaningEvery"},
	{"fixtureMeaningScoped", "meaningScoped"},
	{"fixtureMeaningJoined", "meaningJoined"},
	{"fixtureMeaningSeveral", "meaningSeveral"},
	{"fixtureMeaningSeveralJoined", "meaningSeveralJoined"},
	{"fixtureMeaningJoinedUntil", "meaningJoinedUntil"},
	{"fixtureMeaningSeveralJoinedUntil", "meaningSeveralJoinedUntil"},
	{"fixtureBM25ReadWide", "bm25Read[searchBM25Wide]"},
	{"fixtureBM25ReadNarrow", "bm25Read[searchBM25Narrow]"},
	{"fixtureBM25ReadSeveralWide", "bm25ReadSeveral[searchBM25Wide]"},
	{"fixtureBM25ReadSeveralNarrow", "bm25ReadSeveral[searchBM25Narrow]"},
	{"fixtureBM25ReadUntilWide", "bm25ReadUntil[searchBM25Wide]"},
	{"fixtureBM25ReadUntilNarrow", "bm25ReadUntil[searchBM25Narrow]"},
	{"fixtureBM25ReadSeveralUntilWide", "bm25ReadSeveralUntil[searchBM25Wide]"},
	{"fixtureBM25ReadSeveralUntilNarrow", "bm25ReadSeveralUntil[searchBM25Narrow]"},
	{"fixtureBM25Count", "bm25Count"},
	{"fixtureBM25CountSeveral", "bm25CountSeveral"},
	{"fixtureBM25CountUntil", "bm25CountUntil"},
	{"fixtureBM25CountSeveralUntil", "bm25CountSeveralUntil"},
}

type searchFixtureSpan struct {
	Source       string `json:"source"`
	First        int    `json:"first"`
	Last         int    `json:"last"`
	SHA256       string `json:"sha256"`
	Span         string `json:"span"`
	Fixture      string `json:"fixture"`
	FixtureFirst int    `json:"fixture_first"`
	FixtureLast  int    `json:"fixture_last"`
}

type searchFixtureManifest struct {
	Revision     string              `json:"revision"`
	Module       string              `json:"module"`
	Package      string              `json:"package"`
	Pattern      string              `json:"pattern"`
	Sources      map[string]string   `json:"sources"`
	Files        map[string]string   `json:"files"`
	Declarations []searchFixtureSpan `json:"declarations"`
	Assemblies   []struct {
		File         string `json:"file"`
		Install      string `json:"install"`
		Prefix       string `json:"prefix"`
		Declarations []int  `json:"declarations"`
	} `json:"assemblies"`
	OpaqueCallbacks []struct {
		searchFixtureSpan
		Name string `json:"name"`
	} `json:"opaque_callbacks"`
	OpaqueTypes []struct {
		searchFixtureSpan
		Install string `json:"install"`
	} `json:"opaque_types"`
	Pins []struct {
		Fixture string `json:"fixture"`
		SHA256  string `json:"sha256"`
	} `json:"pins"`
	Variants []struct {
		Name         string `json:"name"`
		Add          string `json:"add"`
		Replacements []struct {
			File string `json:"file"`
			Old  string `json:"old"`
			New  string `json:"new"`
		} `json:"replacements"`
	} `json:"variants"`
}

func searchFixtureDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func searchFixtureInputs(t *testing.T) (searchFixtureManifest, map[string][]byte) {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join(searchFixtureRoot, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest searchFixtureManifest
	if err := json.Unmarshal(encoded, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Revision != "54daa9fd62ace608e9a5be99c2cc6408e5ed9a6f" ||
		manifest.Module != "github.com/sjawhar/envoy" || manifest.Package != searchFixturePackage ||
		manifest.Pattern != "./internal/dispatch/api" ||
		manifest.Sources["packages/envoy/internal/dispatch/api/search.go"] != "7c1bf045b0bfc4e93df52003561e2bafd60f9d3efb61f1040004f09b67f382b6" ||
		manifest.Sources["packages/envoy/internal/dispatch/api/search_bm25.go"] != "c78f0a8cc67578cbf99f72f58c6ddc9ea862c9378c86e22e5b9e42a1735cd6f6" {
		t.Fatal("search fixture has different original builder provenance")
	}
	files := make(map[string][]byte, len(manifest.Files))
	for name, digest := range manifest.Files {
		clean := filepath.ToSlash(filepath.Clean(name))
		if clean != name || strings.HasPrefix(name, "../") || filepath.IsAbs(name) {
			t.Fatalf("fixture input leaves its source root: %s", name)
		}
		data, err := os.ReadFile(filepath.Join(searchFixtureRoot, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if searchFixtureDigest(data) != digest {
			t.Fatalf("search fixture input differs from its digest: %s", name)
		}
		files[name] = data
	}
	for _, declaration := range manifest.Declarations {
		if len(manifest.Sources[declaration.Source]) != 64 || declaration.First < 1 || declaration.Last < declaration.First {
			t.Fatalf("source declaration lacks its original path, span or digest: %+v", declaration)
		}
		span := files[declaration.Span]
		if searchFixtureDigest(span) != declaration.SHA256 || bytes.Count(span, []byte("\n")) != declaration.Last-declaration.First+1 {
			t.Fatalf("original declaration span changed: %s:%d-%d", declaration.Source, declaration.First, declaration.Last)
		}
		if _, err := parser.ParseFile(token.NewFileSet(), declaration.Span, append([]byte("package fixture\n"), span...), 0); err != nil {
			t.Fatalf("source span is not a complete declaration group: %s: %v", declaration.Span, err)
		}
		lines := bytes.SplitAfter(files[declaration.Fixture], []byte("\n"))
		if declaration.FixtureFirst < 1 || declaration.FixtureLast > len(lines) ||
			declaration.FixtureLast-declaration.FixtureFirst != declaration.Last-declaration.First ||
			!bytes.Equal(bytes.Join(lines[declaration.FixtureFirst-1:declaration.FixtureLast], nil), span) {
			t.Fatalf("assembled declaration differs from its original span: %s", declaration.Fixture)
		}
	}
	for _, assembly := range manifest.Assemblies {
		var exact bytes.Buffer
		exact.WriteString(assembly.Prefix)
		for _, index := range assembly.Declarations {
			if index < 0 || index >= len(manifest.Declarations) {
				t.Fatalf("assembly names an absent declaration: %s", assembly.File)
			}
			declaration := manifest.Declarations[index]
			if declaration.Fixture != assembly.File {
				t.Fatalf("assembly mixes its declaration provenance: %s", assembly.File)
			}
			exact.Write(files[declaration.Span])
			exact.WriteByte('\n')
		}
		if !bytes.Equal(exact.Bytes(), files[assembly.File]) {
			t.Fatalf("assembly contains bytes outside its original declaration groups: %s", assembly.File)
		}
	}
	if len(manifest.OpaqueCallbacks) != 16 || len(manifest.OpaqueTypes) != 2 || len(manifest.Pins) != 2 || len(manifest.Variants) != 5 {
		t.Fatal("search fixture lost an opaque boundary, pinned input or mutation control")
	}
	variants := make(map[string]bool, len(manifest.Variants))
	for _, variant := range manifest.Variants {
		if variant.Name == "" || variants[variant.Name] {
			t.Fatalf("fixture variant has an empty or duplicate name: %q", variant.Name)
		}
		variants[variant.Name] = true
		if variant.Add != "" && len(files[variant.Add]) == 0 {
			t.Fatalf("fixture variant lacks its control source: %s", variant.Name)
		}
		for _, replacement := range variant.Replacements {
			original := files["baseline/"+replacement.File+".txt"]
			if replacement.Old == "" || bytes.Count(original, []byte(replacement.Old)) != 1 {
				t.Fatalf("fixture mutation does not identify one original span: %s", variant.Name)
			}
		}
	}
	for _, name := range []string{"baseline", "helper_reads_unused_column", "unresolved_map_store", "unresolved_identifier", "arbitrary_executor"} {
		if !variants[name] {
			t.Fatalf("fixture lacks a required variant: %s", name)
		}
	}
	for _, callback := range manifest.OpaqueCallbacks {
		span := files[callback.Span]
		if callback.First != callback.Last || searchFixtureDigest(span) != callback.SHA256 || !bytes.HasSuffix(span, []byte(" {\n")) {
			t.Fatalf("callback lacks its original one-line signature: %s", callback.Name)
		}
		lines := bytes.SplitAfter(files[callback.Fixture], []byte("\n"))
		if callback.FixtureFirst < 1 || callback.FixtureFirst > len(lines) ||
			!bytes.Equal(lines[callback.FixtureFirst-1], append(bytes.TrimSuffix(span, []byte(" {\n")), '\n')) {
			t.Fatalf("opaque callback changed its original signature: %s", callback.Name)
		}
	}
	for _, opaque := range manifest.OpaqueTypes {
		if searchFixtureDigest(files[opaque.Span]) != opaque.SHA256 || len(manifest.Sources[opaque.Source]) != 64 {
			t.Fatalf("opaque type lacks source mapping: %s", opaque.Install)
		}
	}
	for _, pin := range manifest.Pins {
		if searchFixtureDigest(files[pin.Fixture]) != pin.SHA256 {
			t.Fatalf("dependency pin changed: %s", pin.Fixture)
		}
	}
	if !bytes.Contains(files["go.mod"], []byte("require github.com/jackc/pgx/v5 v5.13.0\n")) ||
		bytes.Contains(files["go.mod"], []byte("replace ")) {
		t.Fatal("fixture does not use the authentic pinned pgx module")
	}
	return manifest, files
}

func TestActualSearchBuilderSourceSpans(t *testing.T) {
	manifest, files := searchFixtureInputs(t)
	loaders := make(map[string]bool, len(manifest.OpaqueCallbacks))
	for _, callback := range manifest.OpaqueCallbacks {
		loaders[callback.Name] = true
	}
	var bodyless int
	for name, data := range files {
		if !strings.HasPrefix(name, "baseline/") || !strings.HasSuffix(name, ".go.txt") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, data, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if fn, ok := node.(*ast.FuncDecl); ok && fn.Body == nil {
				if !loaders[fn.Name.Name] || !strings.HasSuffix(name, "/opaque_loaders.go.txt") {
					t.Errorf("unmapped bodyless declaration %s in %s", fn.Name.Name, name)
				}
				bodyless++
			}
			if call, ok := node.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && loaders[id.Name] {
					t.Errorf("opaque registry callback is invoked: %s", id.Name)
				}
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "load" {
					t.Errorf("registry loader field is invoked in %s", name)
				}
			}
			return true
		})
	}
	if bodyless != 16 {
		t.Fatalf("opaque declaration count = %d, want 16", bodyless)
	}
	indexes, err := parser.ParseFile(token.NewFileSet(), "search_indexes.go", files["baseline/internal/dispatch/store/search_indexes.go.txt"], 0)
	if err != nil {
		t.Fatal(err)
	}
	var indexCount int
	ast.Inspect(indexes, func(node ast.Node) bool {
		if value, ok := node.(*ast.ValueSpec); ok && len(value.Names) == 1 && value.Names[0].Name == "searchIndexes" {
			if literal, ok := value.Values[0].(*ast.CompositeLit); ok {
				indexCount = len(literal.Elts)
			}
		}
		return true
	})
	if indexCount != 11 {
		t.Fatalf("missing-index input mask no longer covers every original index: %d", indexCount)
	}
	entrypoints := string(files["entrypoints.go.txt"])
	for _, reader := range searchFixtureReaders {
		if !strings.Contains(entrypoints, "func "+reader.name+"(") || !strings.Contains(entrypoints, "conn.QueryRow(ctx, pair."+reader.field+")") {
			t.Errorf("missing field-specific real-driver execution: %s", reader.name)
		}
	}
}

func searchFixtureArtifact(t *testing.T, variant string) contractsource.Artifact {
	t.Helper()
	if os.Getenv("LEGION_GO_PROXY") == "" {
		t.Setenv("GOPROXY", "off")
	}
	manifest, files := searchFixtureInputs(t)
	module := map[string][]byte{"go.mod": files["go.mod"], "go.sum": files["go.sum"]}
	for _, assembly := range manifest.Assemblies {
		module[assembly.Install] = bytes.Clone(files[assembly.File])
	}
	for _, opaque := range manifest.OpaqueTypes {
		module[opaque.Install] = bytes.Clone(files[opaque.Fixture])
	}
	module["internal/dispatch/refs/opaque_loaders.go"] = files["baseline/internal/dispatch/refs/opaque_loaders.go.txt"]
	module[searchFixtureEntrypoints] = files["entrypoints.go.txt"]
	var found bool
	for _, candidate := range manifest.Variants {
		if candidate.Name != variant {
			continue
		}
		found = true
		for _, replacement := range candidate.Replacements {
			data, exists := module[replacement.File]
			if !exists || bytes.Count(data, []byte(replacement.Old)) != 1 {
				t.Fatalf("%s mutation does not identify one original source span in %s", variant, replacement.File)
			}
			module[replacement.File] = bytes.Replace(data, []byte(replacement.Old), []byte(replacement.New), 1)
		}
		if candidate.Add != "" {
			delete(module, searchFixtureEntrypoints)
			module["internal/dispatch/api/fixture_control.go"] = files[candidate.Add]
		}
	}
	if !found {
		t.Fatalf("unknown search fixture variant: %s", variant)
	}
	root := t.TempDir()
	for name, data := range module {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	selection := contractsource.BuildSelection{GOOS: "linux", GOARCH: "amd64", Patterns: []string{manifest.Pattern}}
	inputs, err := contractsource.ComputeInputs(root, manifest.Revision, selection)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	program, err := contractsource.Load(ctx, root, inputs, manifest.Pattern)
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
	t.Logf("%s compiler analysis and independent coverage: %s", variant, time.Since(start))
	if elapsed := time.Since(start); elapsed > 60*time.Second {
		t.Errorf("bounded search fixture analysis took %s, limit 60s", elapsed)
	}
	artifactDir := t.TempDir()
	for _, output := range []struct {
		name string
		data any
	}{{"summary.json", summary}, {"coverage.json", coverage}} {
		data, err := json.Marshal(output.data)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(artifactDir, output.name), data, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	artifact, err := contractsource.ReadArtifact(filepath.Join(artifactDir, "summary.json"), filepath.Join(artifactDir, "coverage.json"), manifest.Revision, os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	var pinnedDriver bool
	for source := range artifact.Summary.Files {
		pinnedDriver = pinnedDriver || strings.HasPrefix(source, "module/github.com/jackc/pgx/v5@v5.13.0/")
	}
	if !pinnedDriver {
		t.Fatal("summary lacks original pinned pgx/v5 v5.13.0 source hashes")
	}
	return artifact
}

func searchFixtureSiteUses(t *testing.T, site contractsource.Site, table, column string) bool {
	t.Helper()
	for _, dependency := range site.Dependencies {
		if dependency.Table == table && (column == "" || dependency.AllColumns || slices.Contains(dependency.Columns, column)) {
			return true
		}
	}
	for _, statement := range site.Statements {
		used, err := contractstore.Uses(statement, contractstore.Change{Table: table, Column: column, Kind: "dropped"})
		if err != nil {
			t.Errorf("%s produced incomplete SQL: %v", site.Key.Declaration.Name, err)
			continue
		}
		if used {
			return true
		}
	}
	return false
}

func searchFixtureCoverage(t *testing.T, artifact contractsource.Artifact) {
	t.Helper()
	if len(artifact.Summary.Unknown) != 0 {
		t.Errorf("search execution coverage is unresolved: %v", artifact.Summary.Unknown)
	}
	want := make(map[string]bool, len(searchFixtureReaders))
	for _, reader := range searchFixtureReaders {
		want[reader.name] = false
	}
	for _, site := range artifact.Summary.Sites {
		name := site.Key.Declaration.Name
		if _, exists := want[name]; !exists || site.Location.File != searchFixtureEntrypoints || site.Key.Target.Package != "github.com/jackc/pgx/v5" || site.Key.Target.Name != "QueryRow" {
			t.Errorf("execution outside explicit pgx search entrypoints: %+v", site)
			continue
		}
		if want[name] {
			t.Errorf("duplicate search field execution: %s", name)
		}
		want[name] = true
		if len(site.Unknown) != 0 {
			t.Errorf("original search builder remains unresolved at %s: %v", name, site.Unknown)
		}
		for _, target := range []struct{ table, column string }{{"search_items", "search"}, {"issues", "key"}} {
			if !searchFixtureSiteUses(t, site, target.table, target.column) {
				t.Errorf("%s lost used dependency %s.%s", name, target.table, target.column)
			}
		}
	}
	if len(artifact.Summary.Sites) != len(want) {
		t.Errorf("search execution count = %d, want %d", len(artifact.Summary.Sites), len(want))
	}
	for name, present := range want {
		if !present {
			t.Errorf("search builder field execution disappeared: %s", name)
		}
	}
	var executions int
	for _, entry := range artifact.Coverage.Entries {
		if entry.Execution != nil && entry.Key.Package == searchFixturePackage {
			executions++
		}
	}
	if executions != len(want) {
		t.Errorf("independent compiler search execution coverage = %d, want %d", executions, len(want))
	}
}

func TestActualSearchBuilderCoverageAndContractions(t *testing.T) {
	artifact := searchFixtureArtifact(t, "baseline")
	t.Run("all_fields_and_input_combinations", func(t *testing.T) {
		searchFixtureCoverage(t, artifact)
	})
	for _, target := range []struct{ table, column string }{
		{"search_items", "search"}, {"search_items", "text"}, {"search_items", "written_at"},
		{"issues", "key"}, {"issues", "title"}, {"issues", "status"}, {"projects", "key"},
	} {
		t.Run("used_"+target.table+"_"+target.column+"_refuses", func(t *testing.T) {
			uses, err := contractstore.ArtifactUses(artifact, []contractstore.Change{{Table: target.table, Column: target.column, Kind: "dropped"}})
			if err != nil || len(uses) == 0 {
				t.Fatalf("resolved used column did not refuse %s.%s: uses=%+v err=%v", target.table, target.column, uses, err)
			}
			for _, use := range uses {
				if !strings.Contains(use.Source, searchFixtureEntrypoints+":") {
					t.Errorf("used-column refusal lost real execution source: %+v", use)
				}
			}
		})
	}
	t.Run("selective_projects_unused_name_admitted", func(t *testing.T) {
		var readProject bool
		for _, site := range artifact.Summary.Sites {
			readProject = readProject || searchFixtureSiteUses(t, site, "projects", "key")
			if searchFixtureSiteUses(t, site, "projects", "name") {
				t.Errorf("original column-selective project read acquired projects.name: %s", site.Key.Declaration.Name)
			}
		}
		if !readProject {
			t.Error("unused-column admission did not exercise a read of projects")
		}
		uses, err := contractstore.ArtifactUses(artifact, []contractstore.Change{{Table: "projects", Column: "name", Kind: "dropped"}})
		if err != nil || len(uses) != 0 {
			t.Fatalf("unused projects.name contraction refused: uses=%+v err=%v", uses, err)
		}
	})
}

func TestActualSearchBuilderHelperMutationReversesAdmission(t *testing.T) {
	artifact := searchFixtureArtifact(t, "helper_reads_unused_column")
	searchFixtureCoverage(t, artifact)
	uses, err := contractstore.ArtifactUses(artifact, []contractstore.Change{{Table: "projects", Column: "name", Kind: "dropped"}})
	if err != nil || len(uses) == 0 {
		t.Fatalf("helper mutation reading projects.name did not reverse admission: uses=%+v err=%v", uses, err)
	}
	if !slices.ContainsFunc(uses, func(use contractstore.Use) bool {
		return strings.Contains(use.Source, "fixtureKeyword")
	}) {
		t.Errorf("helper dependency did not reach the original keyword field execution: %+v", uses)
	}
}

func searchFixtureUnknownControl(t *testing.T, variant, function string, receiver bool) {
	t.Helper()
	artifact := searchFixtureArtifact(t, variant)
	if len(artifact.Summary.Unknown) != 0 {
		t.Fatalf("%s control was masked by missing execution coverage: %v", variant, artifact.Summary.Unknown)
	}
	if len(artifact.Summary.Sites) != 1 {
		t.Fatalf("%s control has neighboring execution sites: %+v", variant, artifact.Summary.Sites)
	}
	var executions int
	for _, entry := range artifact.Coverage.Entries {
		if entry.Execution != nil && entry.Key.Package == searchFixturePackage {
			executions++
		}
	}
	if executions != 1 {
		t.Fatalf("%s compiler execution count = %d, want 1", variant, executions)
	}
	var found bool
	for _, site := range artifact.Summary.Sites {
		if site.Key.Declaration.Name != function {
			continue
		}
		found = true
		if len(site.Unknown) == 0 {
			t.Errorf("%s discarded unresolved state: %+v", variant, site)
		}
		var receiverUnknown bool
		for _, reason := range site.Unknown {
			if strings.Contains(reason, "supported driver") || strings.Contains(reason, "driver source") {
				t.Errorf("%s lacks authentic driver provenance: %s", variant, reason)
			}
			receiverUnknown = receiverUnknown || strings.Contains(reason, "effective SQL receiver implementation is unresolved")
		}
		if receiverUnknown != receiver {
			t.Errorf("%s uncertainty came from the wrong receiver: %+v", variant, site)
		}
		if !receiver && (site.Key.Target.Package != "github.com/jackc/pgx/v5" || site.Key.Target.Name != "QueryRow") {
			t.Errorf("%s did not reach its real pgx execution: %+v", variant, site)
		}
	}
	if !found {
		t.Fatalf("%s control execution disappeared", variant)
	}
	uses, err := contractstore.ArtifactUses(artifact, []contractstore.Change{{Table: "search_fixture_unrelated", Column: "unused", Kind: "dropped"}})
	if err == nil {
		t.Fatalf("%s authorized contraction despite unresolved execution: uses=%+v", variant, uses)
	}
	if !strings.Contains(err.Error(), function) || !strings.Contains(err.Error(), "internal/dispatch/api/fixture_control.go:") {
		t.Fatalf("%s refusal did not come from its own execution: %v", variant, err)
	}
}

func TestActualSearchBuilderUnresolvedMapStoreRefuses(t *testing.T) {
	searchFixtureUnknownControl(t, "unresolved_map_store", "fixtureUnresolvedStore", false)
}

func TestActualSearchBuilderUnresolvedIdentifierRefuses(t *testing.T) {
	searchFixtureUnknownControl(t, "unresolved_identifier", "fixtureUnresolvedIdentifier", false)
}

func TestActualSearchBuilderArbitraryExecutorRemainsUnknown(t *testing.T) {
	searchFixtureUnknownControl(t, "arbitrary_executor", "fixtureArbitraryExecutor", true)
}

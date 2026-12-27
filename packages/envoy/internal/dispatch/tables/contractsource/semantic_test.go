package contractsource

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

var databaseFreeFixture = sync.OnceValues(func() (*Program, error) {
	root := filepath.Join(fixtureRoot, "databasefree")
	if err := writeFixtureFiles(root, map[string]string{
		"go.mod": "module example.com/databasefree\n\ngo 1.27\n",
		"main.go": `package main
import (
	"fmt"
	"net"
)
var Dial = net.Dial
func main() { fmt.Println("hello") }
`,
	}); err != nil {
		return nil, err
	}
	return loadFixtureProgram(root, "./...")
})

func databaseFreeProgram(t *testing.T) *Program {
	t.Helper()
	program, err := databaseFreeFixture()
	if err != nil {
		t.Fatal(err)
	}
	return program
}

func TestAnalyzeDatabaseFreeRuntimeHasNoSQLUnknown(t *testing.T) {
	manifest, err := Analyze(databaseFreeProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Unknown) != 0 || len(manifest.Sites) != 0 {
		t.Fatalf("database-free source invented execution obligations: sites=%+v unknown=%v", manifest.Sites, manifest.Unknown)
	}
}

func TestSummaryCoverageRejectsEmptyDependencyOmission(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod":  "module example.com/emptydependency\n\ngo 1.27\n",
		"main.go": "package main\nfunc main() {}\n",
	})
	program := semanticProgram(t, root)
	manifest, err := Analyze(program)
	if err != nil {
		t.Fatal(err)
	}
	coverage, err := ExpectedCoverage(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifySummary(manifest, coverage); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Accounting) == 0 {
		t.Fatal("fixture has no independent coverage entries")
	}
	manifest.Accounting = slices.Delete(manifest.Accounting, 0, 1)
	if err := VerifySummary(manifest, coverage); err == nil || !strings.Contains(err.Error(), "coverage") {
		t.Fatalf("empty-dependency inventory omission accepted: %v", err)
	}
}

func TestReadArtifactRejectsTamperedArchiveBytes(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod":  "module example.com/artifactcheck\n\ngo 1.27\n",
		"main.go": "package main\nfunc main() {}\n",
	})
	program := semanticProgram(t, root)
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
	out := t.TempDir()
	summaryPath := filepath.Join(out, "summary.json")
	coveragePath := filepath.Join(out, "coverage.json")
	writeJSONFile(t, summaryPath, manifest)
	writeJSONFile(t, coveragePath, coverage)

	if _, err := ReadArtifact(summaryPath, coveragePath, sampleRevision, os.DirFS(root)); err != nil {
		t.Fatalf("valid artifact refused: %v", err)
	}
	if _, err := ReadArtifact(summaryPath, coveragePath, strings.Repeat("a", 40), os.DirFS(root)); err == nil {
		t.Fatal("wrong revision accepted")
	}
	changed := manifest
	changed.Unknown = append(slices.Clone(manifest.Unknown), "changed")
	changedPath := filepath.Join(out, "changed.json")
	writeJSONFile(t, changedPath, changed)
	if _, err := ReadArtifact(changedPath, coveragePath, sampleRevision, os.DirFS(root)); err == nil {
		t.Fatal("changed summary accepted")
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc main() { _ = 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadArtifact(summaryPath, coveragePath, sampleRevision, os.DirFS(root)); err == nil {
		t.Fatal("tampered original source archive accepted")
	}
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func semanticProgram(t *testing.T, root string) *Program {
	t.Helper()
	program, err := Load(context.Background(), root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	return program
}

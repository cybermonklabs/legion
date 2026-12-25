package floorreads_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/floorreads"
)

const (
	bus    = "github.com/sjawhar/envoy/internal/bus"
	intake = "github.com/sjawhar/legion/daemon/internal/intake"
	marker = "// allowed read"
)

func TestAReadBySubjectOrStartTimeOutsideTheReadersIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), floorreads.Analyzer,
		"github.com/sjawhar/envoy/internal/storedreads", "github.com/sjawhar/envoy/internal/dispatch/outbox",
		"github.com/sjawhar/envoy/internal/lint/floorreads")
}

func TestTheReadersMakeOnlyTheirOwnKindOfReadAndCountIt(t *testing.T) {
	t.Parallel()
	tree := analysistest.TestData()
	results := analysistest.Run(t, tree, floorreads.Analyzer, bus, intake)
	for _, path := range []string{bus, intake} {
		want := markedReads(t, tree, path)
		if want == 0 {
			t.Errorf("UNKNOWN: no line of %s's fixture carries %q, so the count of allowed reads has nothing to match", path, marker)
		}
		checkVisited(t, results, path, want)
	}
}

func TestAnAllowlistEntryThatHoldsNoReadIsReported(t *testing.T) {
	t.Parallel()
	tree := filepath.Join(analysistest.TestData(), "blind")
	results := analysistest.Run(t, tree, floorreads.Analyzer, bus, intake)
	for _, path := range []string{bus, intake} {
		checkVisited(t, results, path, markedReads(t, tree, path))
	}
}

func checkVisited(t *testing.T, results []*analysistest.Result, path string, want int) {
	t.Helper()
	passes := 0
	for _, result := range results {
		if result.Action.Package.PkgPath != path || result.Action.Err != nil {
			continue
		}
		passes++
		visited, ok := result.Action.Result.(floorreads.Visited)
		if !ok {
			t.Errorf("%s: the result is %T, want floorreads.Visited", result.Action.Package.ID, result.Action.Result)
			continue
		}
		if visited.AllowedSites != want {
			t.Errorf("%s: floorreads counted %d allowed reads, want %d, the lines of the fixture's non-test files that carry %q", result.Action.Package.ID, visited.AllowedSites, want, marker)
		}
	}
	if passes == 0 {
		t.Errorf("UNKNOWN: no pass of floorreads ran on %s", path)
	}
}

func markedReads(t *testing.T, tree, path string) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(tree, "src", filepath.FromSlash(path), "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("UNKNOWN: %s holds no Go file of %s", tree, path)
	}
	marked := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		marked += strings.Count(string(data), marker)
	}
	return marked
}

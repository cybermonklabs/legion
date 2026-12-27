package astread

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// sourceChecks is packages/envoy/source_checks.bzl, whose _ANALYSIS_TABLES the Bazel guard
// requires in each owning library's srcs. The path is the same from this package's directory in
// the tree and in the test's runfiles.
const sourceChecks = "../../../../source_checks.bzl"

var (
	bazelTables = regexp.MustCompile(`(?s)\n_ANALYSIS_TABLES = \[\n(.*?)\n\]\n`)
	bazelTable  = regexp.MustCompile(`^    "([^"]+)",$`)
)

// TestAnalysisTablesAreTheBazelGuardsTables holds AnalysisTables to _ANALYSIS_TABLES: a table one
// names and the other does not is either read by a rule as source text, or kept out of no
// library's srcs.
func TestAnalysisTablesAreTheBazelGuardsTables(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile(sourceChecks)
	if err != nil {
		t.Fatal(err)
	}
	list := bazelTables.FindSubmatch(text)
	if list == nil {
		t.Fatalf("%s holds no _ANALYSIS_TABLES list in the form the test reads", sourceChecks)
	}
	var bazel []string
	for _, line := range strings.Split(string(list[1]), "\n") {
		entry := bazelTable.FindStringSubmatch(line)
		if entry == nil {
			t.Fatalf("the test cannot read line %q of _ANALYSIS_TABLES in %s", line, sourceChecks)
		}
		bazel = append(bazel, entry[1])
	}
	if len(bazel) == 0 {
		t.Fatalf("the test read no name from _ANALYSIS_TABLES in %s", sourceChecks)
	}
	for _, name := range bazel {
		if !slices.Contains(AnalysisTables, name) {
			t.Errorf("_ANALYSIS_TABLES in %s names %s, and astread.AnalysisTables does not", sourceChecks, name)
		}
	}
	for _, name := range AnalysisTables {
		if !slices.Contains(bazel, name) {
			t.Errorf("astread.AnalysisTables names %s, and _ANALYSIS_TABLES in %s does not", name, sourceChecks)
		}
	}
}

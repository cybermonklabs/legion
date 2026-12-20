package livecommits_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/livecommits"
)

// docsPackage is the package the rule reads.
const docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"

// docsTest is the ID of docs' test variant, the one pass that judges the rule.
const docsTest = docsPackage + " [" + docsPackage + ".test]"

// A call that can commit into a document and that no row of liveCommitRows exercises, no entry of
// NonRoomCommitSites names and no listed call that commits nothing covers is reported: the plant
// plantedLiveCommit's transaction, a Server.Apply with an empty callback, each writer, called by
// its bare name or as a method, ygo's guarded restore, crdt's applies, the other transactions, a
// transaction in a function literal (keyed by the function that holds it), an apply outside every
// function, and calls in functions that only a row literal liveCommitRows does not return, or a row
// whose exercises the rule cannot read, names. A listed Server.Apply whose callback names its
// transaction, calls a transaction, calls a writer a row exercises, is no function literal or is
// missing is reported, and so is a listed transaction whose callback names its parameter, is not
// empty, is no function literal or is missing; so is a row whose exercises the rule cannot read.
// Calls in functions a row exercises through a package-level list, its own list, an append's first
// list, the list an append spreads, a constant an append adds, or a row written by position, a
// function and a method of NonRoomCommitSites, listed calls whose callbacks commit nothing, an
// Apply on a field that is not srv or on a variable srv, a crdt function that is no apply, an
// ApplyUpdate selected on another name than crdt, a writer called outside a listed callback and a
// test file's transaction are not.
func TestACommitNoRowHoldsIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), livecommits.Analyzer, docsPackage)
}

// A test pass whose files declare no liveCommitRows, and one whose non-test files hold no call
// that can commit into a document, each report the absence at the package clause of the first
// file.
func TestAGoneRowListOrCommitIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"nocensus", "nosite"} {
		linttest.RunTestPass(t, filepath.Join(analysistest.TestData(), tree), livecommits.Analyzer, docsPackage)
	}
}

// A commit no row drives in a non-test file the build leaves out (//go:build odatrace, which no
// linux tag set of CI selects) is reported from the file's syntax, in the test pass alone; a test
// file the build leaves out and a file the build leaves out whose package clause names another
// package are not read.
func TestACommitInAFileTheBuildLeavesOutIsReported(t *testing.T) {
	t.Parallel()
	want := []string{
		docsTest + " internal/dispatch/docs/tagged.go:8: livecommits: the call of rewriteLive in plantedTaggedCommit maps to no row of TestEveryCommitIntoALiveRoomIsClassifiedOnce, " +
			"no listed document that is no room's and no listed call that commits nothing: add a row that drives plantedTaggedCommit into a live room and name it in the row's exercises, " +
			"or, where it commits into a document that is no room's, name it in livecommits.NonRoomCommitSites with that document",
	}
	if got, _ := linttest.Diagnostics(t, filepath.Join(analysistest.TestData(), "ignored"), livecommits.Analyzer, docsPackage); !slices.Equal(got, want) {
		t.Errorf("the diagnostics are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A non-test file the build leaves out that does not parse is reported at the package clause of
// the package's first file: a rule that cannot read a file passes every commit in it.
func TestAFileTheRuleCannotParseIsReported(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	docs := filepath.Join(dir, "src", filepath.FromSlash(docsPackage))
	if err := os.MkdirAll(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"rooms.go":   "package docs\n\nfunc rewriteLive() {}\n\nfunc repair() { rewriteLive() }\n",
		"garbled.go": "//go:build odatrace\n\npackage docs\n\nfunc garbled() {\n",
		"commit_classification_test.go": "package docs\n\ntype liveCommitRow struct{ exercises []string }\n\n" +
			"func liveCommitRows() []liveCommitRow { return []liveCommitRow{{exercises: []string{\"repair\"}}} }\n",
	} {
		if err := os.WriteFile(filepath.Join(docs, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const want = docsTest + " internal/dispatch/docs/rooms.go:1: livecommits: the rule cannot parse garbled.go, a file the build leaves out: "
	got, _ := linttest.Diagnostics(t, dir, livecommits.Analyzer, docsPackage)
	if len(got) != 1 || !strings.HasPrefix(got[0], want) {
		t.Errorf("the diagnostics are\n%s\nwant one that starts\n%s", strings.Join(got, "\n"), want)
	}
}

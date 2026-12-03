package projectionwrites

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
)

// main is the file of the testdata's main package, whose functions the rows' census names.
const mainFile = "cmd/server/main.go"

// census is the rows' census: the sites and writers of the testdata's main package, and refs'
// queueStamp covered by api's answerCommentDelivery.
var census = Census{
	RuntimeTableSites: []RuntimeTableSite{
		{Function: Function{mainFile, "main.pinAnchors"}, Verb: "update", Table: "table", Tables: []string{"comments"}, Sets: []string{"the anchor's block_id key"}},
		{Function: Function{mainFile, "main.runtime"}, Verb: "insert into", Table: `"notes"`},
		{Function: Function{mainFile, "main.blocksAt"}, Verb: "delete from", Table: "table", Tables: []string{"document_blocks"}},
		{Function: Function{mainFile, "main.misSet"}, Verb: "update", Table: "table", Tables: []string{"comments"}, Sets: []string{"the anchor's block_id key"}},
		{Function: Function{mainFile, "main.staleSite"}, Verb: "update", Table: "table"},
		{Function: Function{mainFile, "main.goneSite"}, Verb: "update", Table: "table"},
	},
	CommentsRowWriters: []Function{{mainFile, "main.listedComments"}, {mainFile, "main.staleWriter"}, {mainFile, "main.goneWriter"}},
	CoveredAbove: []Covered{{
		Writer:  Function{"internal/dispatch/refs/refs.go", "refs.queueStamp"},
		Caller:  Function{"internal/dispatch/api/api.go", "api.*server.answerCommentDelivery"},
		Through: "refs.QueueStamp",
	}},
}

// roots are the testdata's roots: the main package, the test package of refs, which holds refs and
// not api, and a test package that imports a test helper.
var roots = []string{"github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/internal/dispatch/refs", "github.com/sjawhar/envoy/internal/tested"}

// The rule of the deleted TestNoProjectionRowIsWrittenWithoutTheStore's source scan: the // want
// rows of the main package cmd/server hold each branch (an insert, a delete, an update of a
// projected column, an unreadable set list and assignment, an anchor's artifact_id key, a write in
// a literal, a write whose table is built at run time unnamed, named and held, named with other
// sets, and stale, and a writer of comments unlisted and stale), and its allowed forms (a write
// a store write covers, directly, through a call and through a literal, an update of no projected
// column or of an anchor key its tuple does not state, a read, prose after a write's head, and a
// named runtime site that reaches no projected table). The plant of the c-rules control, a purge
// of a comments row in a test helper, is reported twice by the test package that imports it, at
// the helper's line; the same shape in that test's own _test.go file is not. refs' queueStamp,
// which CoveredAbove names, is reported by no root: the test package of refs takes it as covered,
// and the main package sees api's answerCommentDelivery cover it.
func TestEveryHeldWriteIsCoveredByAStoreWrite(t *testing.T) {
	t.Parallel()
	helper := "internal/tested [internal/tested.test]: internal/helper/helper.go:7: projectionwrites: "
	expect(t, reported(t, analysistest.TestData(), newAnalyzer(census), roots...),
		helper+"delete from comments inside helper.PlantedCommentPurge, which no store write reaches",
		helper+"internal/helper/helper.go#helper.PlantedCommentPurge makes, unmakes or sets a projected column of a comments row (delete from comments at line 7), and it is none of the 3 writers of comments the rule names",
	)
}

// A write in a raw literal whose head is on a line after the literal's first is reported at the
// head's own line and column, not at the column the literal opens at.
func TestARawLiteralsWriteIsReportedAtItsHead(t *testing.T) {
	t.Parallel()
	found := false
	for _, result := range analysistest.Run(t, analysistest.TestData(), newAnalyzer(census), roots[0]) {
		if result.Pass == nil {
			continue
		}
		for _, diagnostic := range result.Diagnostics {
			if !strings.Contains(diagnostic.Message, "main.rawRuntime") {
				continue
			}
			found = true
			// The head, update, follows the line's one tab.
			if at := result.Pass.Fset.Position(diagnostic.Pos); at.Column != 2 {
				t.Errorf("%s: %s, want column 2, the head's", at, diagnostic.Message)
			}
		}
	}
	if !found {
		t.Error("no diagnostic names main.rawRuntime")
	}
}

// The same writer with no entry of CoveredAbove is reported by the root that holds refs and not
// api, at its own line, with the entry it needs; the main package, which holds api, still sees it
// covered.
func TestAWriterCoveredAboveWithNoEntryIsReportedBelow(t *testing.T) {
	t.Parallel()
	uncovered := census
	uncovered.CoveredAbove = nil
	got := reported(t, analysistest.TestData(), newAnalyzer(uncovered), roots...)
	got = slices.DeleteFunc(got, func(line string) bool { return strings.HasPrefix(line, "internal/tested ") })
	expect(t, got,
		"internal/dispatch/refs_test [internal/dispatch/refs.test]: internal/dispatch/refs/refs.go:7: projectionwrites: update block_refs setting source_seq (the link's tuple, as its legacy_source_seq) inside refs.queueStamp, which no store write reaches: "+
			"a row of a projected table is made, unmade or given a column a tuple projects only beside the store write that states it. Where a caller in a package above covers it, name it in projectionwrites.CoveredAbove, as {Writer: internal/dispatch/refs/refs.go#refs.queueStamp, Caller: <the covering caller>}",
	)
}

// An entry of CoveredAbove whose caller no longer calls a store writer, and one whose caller no
// longer reaches its writer, are reported stale by the root that holds the caller, at the
// caller's declaration; the writers they leave uncovered are reported at their own lines there.
// The root that holds the writers and not the callers takes them as covered still.
func TestAStaleEntryOfCoveredAboveIsReportedWhereTheCallerIs(t *testing.T) {
	t.Parallel()
	stale := Census{CoveredAbove: []Covered{
		{Writer: Function{"internal/dispatch/refs/refs.go", "refs.queueStamp"}, Caller: Function{"internal/dispatch/api/api.go", "api.*server.answerCommentDelivery"}, Through: "refs.QueueStamp"},
		{Writer: Function{"internal/dispatch/refs/refs.go", "refs.queueOther"}, Caller: Function{"internal/dispatch/api/api.go", "api.*server.otherDelivery"}, Through: "refs.QueueOther"},
	}}
	root := "cmd/server: internal/dispatch/"
	expect(t, reported(t, filepath.Join(analysistest.TestData(), "stale"), newAnalyzer(stale),
		"github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/internal/dispatch/refs"),
		root+"api/api.go:12: projectionwrites: projectionwrites.CoveredAbove names internal/dispatch/api/api.go#api.*server.answerCommentDelivery as covering internal/dispatch/refs/refs.go#refs.queueStamp, and it no longer calls a store writer",
		root+"api/api.go:17: projectionwrites: projectionwrites.CoveredAbove names internal/dispatch/api/api.go#api.*server.otherDelivery as covering internal/dispatch/refs/refs.go#refs.queueOther through refs.QueueOther, and it no longer reaches that writer",
		root+"refs/refs.go:13: projectionwrites: update block_refs setting kind (the link's tuple, as its kind) inside refs.queueOther, which no store write reaches",
		root+"refs/refs.go:6: projectionwrites: update block_refs setting source_seq (the link's tuple, as its legacy_source_seq) inside refs.queueStamp, which no store write reaches",
	)
}

// Each function the censuses name is in a file of the module, packages/envoy, so an entry whose
// file was moved or deleted fails here rather than in no root at all.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	var entries []Function
	for _, site := range RuntimeTableSites {
		entries = append(entries, site.Function)
	}
	entries = append(entries, CommentsRowWriters...)
	for _, covered := range CoveredAbove {
		entries = append(entries, covered.Writer, covered.Caller)
	}
	for _, entry := range entries {
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(entry.File))); err != nil {
			t.Errorf("%s names %s, which is no file of the module: %v", entry.Name, entry.File, err)
		}
	}
}

// recorder takes analysistest's complaints in place of a *testing.T, so a test can judge a
// diagnostic that analysistest cannot match to a // want row: one a root reports in a file of
// another package.
type recorder struct {
	complaints []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.complaints = append(r.complaints, fmt.Sprintf(format, args...))
}

// reported runs a over patterns of dir, holding each // want row of a pass's own files as
// analysistest holds it, and returns each diagnostic a pass reports in a file of another package
// as "<pass>: <file>:<line>: <message>", the pass named by its package's ID and the file by its
// path in the module, each less the module's path, sorted.
func reported(t *testing.T, dir string, a *analysis.Analyzer, patterns ...string) []string {
	t.Helper()
	var complaints recorder
	results := analysistest.Run(&complaints, dir, a, patterns...)
	module := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy")
	var got, elsewhere []string
	for _, result := range results {
		if result.Pass == nil {
			continue
		}
		own := map[string]bool{}
		for _, file := range result.Pass.Files {
			own[result.Pass.Fset.File(file.Pos()).Name()] = true
		}
		for _, diagnostic := range result.Diagnostics {
			at := result.Pass.Fset.Position(diagnostic.Pos)
			if own[at.Filename] {
				continue
			}
			file, err := filepath.Rel(module, at.Filename)
			if err != nil {
				t.Fatal(err)
			}
			pass := strings.ReplaceAll(result.Action.Package.ID, "github.com/sjawhar/envoy/", "")
			got = append(got, fmt.Sprintf("%s: %s:%d: %s", pass, filepath.ToSlash(file), at.Line, diagnostic.Message))
			elsewhere = append(elsewhere, fmt.Sprintf(":%d:%d: unexpected diagnostic: %s", at.Line, at.Column, diagnostic.Message))
		}
	}
	// analysistest matches a diagnostic to the // want rows of the reporting pass's own files
	// alone, so it takes each of those for unexpected. Anything else it says is a fault.
	for _, complaint := range complaints.complaints {
		if !slices.ContainsFunc(elsewhere, func(suffix string) bool { return strings.HasSuffix(complaint, suffix) }) {
			t.Errorf("analysistest: %s", complaint)
		}
	}
	slices.Sort(got)
	return got
}

// expect holds got to want, line by line, each line of want the start of its line of got.
func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	matches := len(got) == len(want)
	for index := range want {
		if !matches {
			break
		}
		matches = strings.HasPrefix(got[index], want[index])
	}
	if !matches {
		t.Errorf("the roots report in other packages' files\n\t%s\nwant lines starting\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

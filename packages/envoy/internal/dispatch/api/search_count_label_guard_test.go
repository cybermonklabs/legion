package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// countedCTE is the capped count of statement, a statement of the present (searchBM25Totals): its
// text from `counted as (` to the totals CTE after it. It fails t unless statement holds one count.
func countedCTE(t testing.TB, statement string) string {
	t.Helper()
	start, end := strings.Index(statement, "counted as ("), strings.Index(statement, "\ntotals as (")
	if strings.Count(statement, "counted as (") != 1 || end < start {
		t.Fatalf("the statement holds no one capped count (counted, then totals):\n%s", statement)
	}
	return statement[start:end]
}

// countIndexMissing is the set of search indexes that holds the capped count's GIN index alone
// (searchBM25CountIndex), as MissingSearchIndexes answers while it alone builds: a statement read
// around it counts the fused hits alone (searchBM25Totals).
func countIndexMissing(t testing.TB) store.SearchIndexSet {
	t.Helper()
	at := slices.IndexFunc(store.SearchIndexes(), func(index store.SearchIndex) bool { return index.Name == searchBM25CountIndex })
	if at < 0 {
		t.Fatalf("store.SearchIndexes holds no %s", searchBM25CountIndex)
	}
	return store.SearchIndexSet(1) << at
}

// searchCountLabelPrecedes names each test the capped count must make after its test of the row's
// own project label (searchBM25Label), by the text that opens it: the match of the words, the
// owner probes (searchBM25OwnerFilter), the access tests inside them (access.Marker opens each)
// and the visibility test (refs.VisibleEnd).
var searchCountLabelPrecedes = []struct{ test, opens string }{
	{"the match of the words", "s.search @@"},
	{"the owner probes", "(case s.kind"},
	{"an access test", access.Marker},
	{"the visibility test", refs.VisibilityMarker},
}

// countLabelFaults is each way count, the capped count of a statement of scope (countedCTE), fails
// to test its row's project label once and before each test of searchCountLabelPrecedes, and none
// where it tests it so. A test the count does not make is a fault too: a count with none of them
// would pass the order unread.
func countLabelFaults(count string, scope searchProjectScope) []string {
	label := searchBM25Label(scope)
	if labels := strings.Count(count, label); labels != 1 {
		return []string{fmt.Sprintf("tests the label %s %d times, want once", label, labels)}
	}
	at := strings.Index(count, label)
	var faults []string
	for _, precedes := range searchCountLabelPrecedes {
		switch first := strings.Index(count, precedes.opens); {
		case first < 0:
			faults = append(faults, "makes no "+precedes.test)
		case first < at:
			faults = append(faults, "makes "+precedes.test+" before the label")
		}
	}
	return faults
}

// The capped count of every statement of the present tests its row's own project label before
// the match of the words and before every owner, access and visibility test (searchBM25Totals), as
// each scan of the bm25 read does (searchBM25Label), so a row of another project that holds a word
// of the query costs the count one comparison rather than its probes: for each kinds set, in the
// count's GIN form and in its form over the fused hits alone while the GIN index is missing, in the
// keyword statement and every meaning statement, from its start alone or to its end, over several
// projects and over one project, whose form is every project's too ($2 empty).
func TestTheCappedCountTestsItsRowsProjectLabelFirst(t *testing.T) {
	t.Parallel()
	checked, shown := map[searchProjectScope]int{}, false
	for _, missing := range []store.SearchIndexSet{0, countIndexMissing(t)} {
		for kinds := searchKinds(0); kinds <= searchNoKind; kinds++ {
			statements := kinds.statementsAround(missing)
			for _, statement := range []struct {
				name  string
				scope searchProjectScope
				text  string
			}{
				{"keyword", searchOneProject, statements.keyword},
				{"keywordUntil", searchOneProject, statements.keywordUntil},
				{"keywordSeveral", searchSeveralProjects, statements.keywordSeveral},
				{"keywordSeveralUntil", searchSeveralProjects, statements.keywordSeveralUntil},
				{"meaningEvery", searchOneProject, statements.meaningEvery},
				{"meaningScoped", searchOneProject, statements.meaningScoped},
				{"meaningJoined", searchOneProject, statements.meaningJoined},
				{"meaningJoinedUntil", searchOneProject, statements.meaningJoinedUntil},
				{"meaningSeveral", searchSeveralProjects, statements.meaningSeveral},
				{"meaningSeveralJoined", searchSeveralProjects, statements.meaningSeveralJoined},
				{"meaningSeveralJoinedUntil", searchSeveralProjects, statements.meaningSeveralJoinedUntil},
			} {
				count := countedCTE(t, statement.text)
				if faults := countLabelFaults(count, statement.scope); len(faults) > 0 {
					t.Errorf("kinds %d, missing %b: %s's count %s", kinds, missing, statement.name, strings.Join(faults, "; "))
					if !shown {
						t.Logf("the first count refused:\n%s", count)
						shown = true
					}
				}
				checked[statement.scope]++
			}
		}
	}
	if checked[searchOneProject] == 0 || checked[searchSeveralProjects] == 0 {
		t.Fatalf("the guard read %d counts of one project and %d of several, want both", checked[searchOneProject], checked[searchSeveralProjects])
	}
	t.Logf("read %d counts of one project or every project and %d of several", checked[searchOneProject], checked[searchSeveralProjects])
}

// TestTheCountLabelGuardSeesALabelOutOfPlace plants the counts the guard must refuse, each made
// from the keyword statement's count: one with no label, one that tests the label after the
// match of the words, the owner probes and their access tests, and one that tests it twice. It
// checks the guard names each fault, and none in the count this build writes.
func TestTheCountLabelGuardSeesALabelOutOfPlace(t *testing.T) {
	t.Parallel()
	count := countedCTE(t, searchKinds(0).statements().keyword)
	if faults := countLabelFaults(count, searchOneProject); len(faults) > 0 {
		t.Fatalf("the guard refuses the keyword statement's count: %s:\n%s", strings.Join(faults, "; "), count)
	}
	label := searchBM25Label(searchOneProject) + " and "
	unlabelled := strings.Replace(count, label, "", 1)
	visibility := strings.Index(unlabelled, refs.VisibilityMarker)
	if unlabelled == count || visibility < 0 {
		t.Fatalf("the keyword statement's count holds no %q and no visibility test to plant around:\n%s", label, count)
	}
	for _, planted := range []struct {
		name, count string
		want        []string
	}{
		{"no label", unlabelled, []string{"tests the label " + searchBM25Label(searchOneProject) + " 0 times, want once"}},
		{"the label after the owner probes", unlabelled[:visibility] + label + unlabelled[visibility:], []string{
			"makes the match of the words before the label", "makes the owner probes before the label", "makes an access test before the label"}},
		{"the label twice", label + count, []string{"tests the label " + searchBM25Label(searchOneProject) + " 2 times, want once"}},
	} {
		if got := countLabelFaults(planted.count, searchOneProject); !slices.Equal(got, planted.want) {
			t.Errorf("%s: the guard names %q, want %q", planted.name, got, planted.want)
		}
	}
}

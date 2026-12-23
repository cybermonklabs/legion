package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// labelCrowd is how many of OTHER's issues hold the word.
const labelCrowd = 30

// newLabelWorld is a fixture of three projects whose items hold one word: SCOPE two issues and a
// comment, OTHER labelCrowd issues, and THIRD one issue, so a search of SCOPE reads past many rows
// of another project.
func newLabelWorld(t *testing.T) *store.Store {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	scope := createInteractionIssue(t, handler, "SCOPE", "Orrery calibration", "The orrery drifts by a degree.")
	createProjectIssue(t, handler, "SCOPE", "Orrery gear train", "The orrery's gears need oiling.")
	searchComment(t, handler, scope.Key, "alice", "The orrery case is cracked.")
	createInteractionIssue(t, handler, "OTHER", "Orrery crowd 0", "An orrery, one of many.")
	for i := 1; i < labelCrowd; i++ {
		createProjectIssue(t, handler, "OTHER", fmt.Sprintf("Orrery crowd %d", i), fmt.Sprintf("Orrery number %d of the crowd.", i))
	}
	createInteractionIssue(t, handler, "THIRD", "Orrery museum", "The museum's orrery.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, context.Background(), database)
	return database
}

// withoutLabel is read, the bm25 read of parameters, with each scan's test of its row's project
// label taken out, as the read was before the label (searchBM25Label): the control both label
// tests compare against. It fails t unless each candidate scan of search_items the read makes
// (`from search_items s`) tests the label; the inner Boolean scan of names holding every word
// (searchBM25EveryWordNames) is not one, and tests none. The scan of a condition's words is the
// words function's (searchConditionWordsFunction), of the arms the read hands it as a literal
// (searchItemsWordsArms), and no scan of the read's own: it feeds the read's cost gate and never
// its answer, and counts the words' candidates of every project, as INFRA-6722 spec v17's R5 lets
// keyword statistics count rows a reader may not read, and each kind reads its own rows from them
// with the label and every other test (TestAnUnreadableMatchCountsTowardTheGateAndIsNeverAnswered).
func withoutLabel(t *testing.T, read string, parameters searchParameters) string {
	t.Helper()
	label := searchBM25Label(parameters.projectScope()) + " and "
	own := strings.Replace(read, store.QuoteLiteral(searchItemsWordsArms), "", 1)
	scans := strings.Count(own, "from search_items s\n")
	if labels := strings.Count(own, label); labels != scans || scans == 0 {
		t.Fatalf("the read tests the project label %d times in its %d candidate scans of search_items, want once in each: %s", labels, scans, read)
	}
	return strings.ReplaceAll(read, label, "")
}

// bm25ReadRows is each row of read as list, kind and id, in its order.
func bm25ReadRows(read searchBM25Read) []string {
	rows := make([]string, len(read.ids))
	for i := range read.ids {
		rows[i] = read.lists[i] + " " + read.kinds[i] + " " + read.ids[i]
	}
	return rows
}

// The bm25 read of a search of one project, on each path, tests each row's own project label
// before the owner probes (searchBM25Label), so a row of another project costs its scan no probe:
// here the probes of the issues' owner rows ran for SCOPE's issues alone, where the read without
// the label ran them for each of OTHER's too. The control is that read without the label, which
// must probe OTHER's issues, or the fixture does not reach the probes.
func TestTheBM25ReadOfAProjectRejectsAnotherProjectsRowsBeforeItsOwnerProbes(t *testing.T) {
	t.Parallel()
	database := newLabelWorld(t)
	ctx := context.Background()
	parameters := searchParameters{text: "orrery", project: "SCOPE", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	for path := range searchBM25Paths {
		probes := func(read string) float64 {
			var loops float64
			for _, node := range explaintest.Nodes(t, explainBM25Read(t, ctx, database, "explain (analyze, format json) ", read, path, parameters)) {
				if node.Relation == "issues" && node.Alias == "i" {
					loops += node.Loops
				}
			}
			return loops
		}
		read := bm25ReadOn(parameters, path)
		if control := probes(withoutLabel(t, read, parameters)); control < labelCrowd {
			t.Fatalf("on path %d the read without the label probed issues' owners %v times, want at least OTHER's %d: the fixture reaches no probe", path, control, labelCrowd)
		}
		if got := probes(read); got >= labelCrowd {
			t.Errorf("on path %d the read probed issues' owners %v times, want fewer than OTHER's %d issues: another project's rows reach the probes", path, got, labelCrowd)
		}
	}
}

// The project label drops no row the owner tests keep, so the read answers the same lists, in the
// same order, with it as without it, on each path: for a search of one project, of several, of
// every project, and of conditions alone, whose newest list tests the label too.
func TestTheBM25ReadAnswersTheSameWithTheProjectLabelAsWithout(t *testing.T) {
	t.Parallel()
	database := newLabelWorld(t)
	ctx := context.Background()
	for _, row := range []struct {
		name     string
		text     string
		project  string
		projects []string
	}{
		{"one project", "orrery", "SCOPE", nil},
		{"another project", "orrery", "OTHER", nil},
		{"several projects", "orrery", "", []string{"SCOPE", "THIRD"}},
		{"every project", "orrery", "", nil},
		{"conditions alone, one project", "-ferryboat", "SCOPE", nil},
	} {
		for path := range searchBM25Paths {
			t.Run(fmt.Sprintf("%s on path %d", row.name, path), func(t *testing.T) {
				parameters := searchParameters{text: row.text, project: row.project, projects: row.projects, limit: searchDefaultLimit,
					who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
				read := bm25ReadOn(parameters, path)
				got := bm25ReadAnswerOf(t, ctx, database, read, path, parameters)
				want := bm25ReadAnswerOf(t, ctx, database, withoutLabel(t, read, parameters), path, parameters)
				if len(want.ids) == 0 {
					t.Fatalf("the read without the label answers nothing for %q: the fixture tests no row", row.text)
				}
				if !slices.Equal(bm25ReadRows(got), bm25ReadRows(want)) {
					t.Errorf("with the label the read answers %v, without it %v", bm25ReadRows(got), bm25ReadRows(want))
				}
			})
		}
	}
}

// The control of TestTheBM25ReadAnswersTheSameWithTheProjectLabelAsWithout, on each path: a label
// that disagrees with its owner, planted by relabelling one of SCOPE's issues OTHER, makes the read
// with the label lose that issue, which the read without it keeps, so the comparison can fail.
func TestTheBM25ReadComparisonSeesAStaleLabel(t *testing.T) {
	t.Parallel()
	database := newLabelWorld(t)
	ctx := context.Background()
	var stale string
	if err := database.Pool.QueryRow(ctx, `update search_items set project_key = 'OTHER'
		where (kind, id) = (select kind, id from search_items where kind = 'issue' and project_key = 'SCOPE' order by id limit 1)
		returning id`).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	parameters := searchParameters{text: "orrery", project: "SCOPE", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	holds := func(answer searchBM25Read) bool {
		return slices.ContainsFunc(bm25ReadRows(answer), func(row string) bool { return strings.HasSuffix(row, " issue "+stale) })
	}
	for path := range searchBM25Paths {
		read := bm25ReadOn(parameters, path)
		if got, want := bm25ReadAnswerOf(t, ctx, database, read, path, parameters), bm25ReadAnswerOf(t, ctx, database, withoutLabel(t, read, parameters), path, parameters); holds(got) || !holds(want) {
			t.Errorf("on path %d, with %s relabelled OTHER, the read with the label holds it: %t, and without it: %t; want false and true", path, stale, holds(got), holds(want))
		}
	}
}

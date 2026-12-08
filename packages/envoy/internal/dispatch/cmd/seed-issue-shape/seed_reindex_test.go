package seedissueshape

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestTheSeededShapeSurvivesReindex holds the seed to the shape after the re-index a server's
// start drains. That drain indexes each comment's, issue message's and ask's text with this
// build's grammar and replaces the source's links with the ones its text states
// (refs.ReindexOwed), so a seed whose items held text naming the issue in no form the parser
// reads would be left with none of their links, and the corpus would be of another shape than
// the one it was seeded with by the time its first server had started.
//
// It seeds the small shape, one copy for each project the check seeds, drains the queues, and
// then, in one REPEATABLE READ snapshot of each copy - the snapshot the settle step of the
// corpus's Job reads it in - holds each arm's rows to what the shape implies and reads the base
// statement's Q(NULL) of the issue (refstest.Base605c67fbBacklinkCountSQL, bound as the oracle
// binds it), which it logs: the plan fixes no count of the seeded issues, and what that read
// answers in the settled template is the baseline of the corpus.
//
// Its control seeds a copy whose first comment holds itemCites, the text the seed wrote in every
// citing item before this build, which names the issue in no form the parser reads: that copy
// holds the shape when its seed commits, and the same drain must leave it holding another, so a
// text the index reads into the shape's links is told from one it reads into none.
func TestTheSeededShapeSurvivesReindex(t *testing.T) {
	t.Parallel()
	projects, err := seededProjects(os.Getenv(projectsEnv), checkedProjects)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	shape := checkedShape()
	for _, project := range projects {
		if _, err := seed(t.Context(), database, project, shape); err != nil {
			t.Fatal(err)
		}
	}
	drainTheReindexQueues(t, database)
	for _, project := range projects {
		counts, q := countsInASnapshot(t, database, project)
		for _, failure := range armFailures(counts, shape) {
			t.Errorf("after the drain %s: %s", shapeIssue(project), failure)
		}
		t.Logf("after the drain %s holds %v, and the base statement counts Q(NULL) = %d",
			shapeIssue(project), counts, q)
	}

	control := storetest.Open(t)
	if _, err := seedCiting(t.Context(), control, defaultProject, shape, oneCommentCitesNothing); err != nil {
		t.Fatal(err)
	}
	seeded, _ := countsInASnapshot(t, control, defaultProject)
	if failures := armFailures(seeded, shape); len(failures) != 0 {
		t.Fatalf("the control's seed does not hold the shape before the drain, so what it holds after one says nothing: %v", failures)
	}
	drainTheReindexQueues(t, control)
	drained, _ := countsInASnapshot(t, control, defaultProject)
	if failures := armFailures(drained, shape); len(failures) == 0 {
		t.Errorf("a copy whose comment holds %q still holds the shape after the drain (%v), so this test cannot tell text the index reads into the shape's links from text it reads into none",
			itemCites, drained)
	}
}

// drainListed is how many rows of each queue one pass of drainTheReindexQueues lists, and
// drainPasses how many passes it makes before it calls the drain stuck: the small shape owes one
// row for each item it writes, and a source's re-index settles its row in every queue that holds
// it, so the drain ends in a pass or two.
const (
	drainListed = 500
	drainPasses = 20
)

// seedOrigins is the deployment the drain reads the seeded text against, which a server reads
// from its own settings (text.ServerOrigins). The text names the issue as `dispatch://<key>`,
// which every deployment reads alike, so no origin of the run changes the links the drain writes.
var seedOrigins = text.NewOrigins("https://dispatch.example")

// drainTheReindexQueues re-indexes the text of every comment, issue message and ask the three
// queues of the re-index owe one (refs.ReindexOwed), until none is owed, which is what the drains
// of a running server do: the block index and the reconciliation of the reference forms hand each
// such row to that same call. What is left owed is the rows that name no text of their own, which
// the call refuses and the document service drains: the `artifact` and `scope` rows a document
// version writes. The seed's citing documents hold no version, so no such row names one, and the
// versions of the issue's own documents hold no reference, so the index those rows owe writes no
// link an arm counts. A row of any other kind left owed fails here rather than passing as a row
// the drain may leave.
func drainTheReindexQueues(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	for pass := 1; ; pass++ {
		texts, others := []refs.Owed{}, []refs.Owed{}
		for _, queue := range []refs.OwedQueue{refs.BlockGrammarOwed, refs.RefsGrammarOwed, refs.RefsFormsOwed} {
			listed, err := refs.ListOwed(ctx, database.Pool, queue, drainListed)
			if err != nil {
				t.Fatalf("list what the re-index queues owe: %v", err)
			}
			for _, source := range listed {
				switch source.Kind {
				case "comment", "message", "ask":
					// A source two queues owe is re-indexed once: the re-index settles its row in
					// each of them, and a second call on the row it settled would write nothing.
					if !slices.ContainsFunc(texts, func(held refs.Owed) bool {
						return held.Kind == source.Kind && held.ID == source.ID
					}) {
						texts = append(texts, source)
					}
				default:
					others = append(others, source)
				}
			}
		}
		if len(texts) == 0 {
			for _, source := range others {
				if source.Kind != "artifact" && source.Kind != "scope" {
					t.Errorf("the queues still owe the %s %s an index, and this drain re-indexes every source but a document and a document's scope",
						source.Kind, source.ID)
				}
			}
			return
		}
		if pass > drainPasses {
			t.Fatalf("%d sources are still owed an index after %d passes of the drain", len(texts), drainPasses)
		}
		for _, source := range texts {
			if _, err := refs.ReindexOwed(ctx, database.Pool, source, seedOrigins); err != nil {
				t.Fatalf("re-index the %s %s: %v", source.Kind, source.ID, err)
			}
		}
	}
}

// countsInASnapshot is each count of readBacks of project's copy and the base statement's Q(NULL)
// of its issue, read in one REPEATABLE READ transaction: every arm and the count then read one
// state of the database, as the settle step of the corpus's Job reads each copy in one snapshot
// of the settled template.
func countsInASnapshot(t *testing.T, database *store.Store, project string) (map[string]int64, int) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the snapshot of %s: %v", project, err)
	}
	defer tx.Rollback(ctx)
	issue := shapeIssue(project)
	counts := map[string]int64{}
	for name, statement := range readBacks {
		var count int64
		if err := tx.QueryRow(ctx, statement, issue).Scan(&count); err != nil {
			t.Fatalf("read %s of %s back: %v", name, issue, err)
		}
		counts[name] = count
	}
	return counts, refstest.BacklinkCount(t, tx, issue, nil)
}

// armFailures is a line for each count of one copy that differs from what the shape implies
// (wantCounts), and none where every one holds: what a copy of the corpus must hold before
// anything is timed on it. The counts no number of a shape states (uncheckedCounts) are left out
// of it, as they are left out of the check of the seed.
func armFailures(counts map[string]int64, shape Shape) []string {
	want := wantCounts(shape)
	failures := []string{}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if counts[name] != want[name] {
			failures = append(failures, fmt.Sprintf("%s is %d, and the shape implies %d", name, counts[name], want[name]))
		}
	}
	return failures
}

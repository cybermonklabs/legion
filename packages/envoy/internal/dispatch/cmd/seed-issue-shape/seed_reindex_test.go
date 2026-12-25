package seedissueshape

import (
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
// statement's Q(NULL) of the issue (refstest.Base5b70d2adBacklinkCountSQL, bound as the oracle
// binds it), which it logs: the plan fixes no count of the seeded issues, and what that read
// answers in the settled template is the baseline of the corpus.
//
// Its control seeds a copy whose first comment holds itemCites, text that names the issue in no
// form the parser reads: that copy holds the shape when its seed commits, and the same drain must
// leave it holding another, so a text the index reads into the shape's links is told from one it
// reads into none.
func TestTheSeededShapeSurvivesReindex(t *testing.T) {
	t.Parallel()
	projects, err := seededProjects(os.Getenv(projectsEnv), checkedProjects)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	shapes := asProjectCopies(checkedShape(), projects)
	if _, err := seed(t.Context(), database, nil, shapes); err != nil {
		t.Fatal(err)
	}
	drainTheReindexQueues(t, database)
	owned := newOwnedCounts(shapes)
	for _, shape := range shapes {
		counts, q := countsInASnapshot(t, database, shape.Key)
		for _, failure := range armFailures(counts, shape, owned) {
			t.Errorf("after the drain %s: %s", shape.Key, failure)
		}
		t.Logf("after the drain %s holds %v, and the base statement counts Q(NULL) = %d", shape.Key, counts, q)
	}

	control := storetest.Open(t)
	controlShapes := []Shape{asOneObjectFile(checkedShape())}
	if _, err := seedCiting(t.Context(), control, nil, controlShapes, oneCommentCitesNothing); err != nil {
		t.Fatal(err)
	}
	controlShape, controlOwned := controlShapes[0], newOwnedCounts(controlShapes)
	seeded, _ := countsInASnapshot(t, control, controlShape.Key)
	if failures := armFailures(seeded, controlShape, controlOwned); len(failures) != 0 {
		t.Fatalf("the control's seed does not hold the shape before the drain, so what it holds after one says nothing: %v", failures)
	}
	drainTheReindexQueues(t, control)
	drained, _ := countsInASnapshot(t, control, controlShape.Key)
	if failures := armFailures(drained, controlShape, controlOwned); len(failures) == 0 {
		t.Errorf("a copy whose comment holds %q still holds the shape after the drain (%v), so this test cannot tell text the index reads into the shape's links from text it reads into none",
			itemCites, drained)
	}
}

func TestZeroCurrentBlockItemsDoNotAddBacklinksOnReindex(t *testing.T) {
	t.Parallel()
	shape := Shape{
		Source: "items with fewer current block links than items", Key: "SHAPE-1",
		Comments: ItemLinks{Items: 2, Links: 1},
		Messages: ItemLinks{Items: 2, Links: 1},
		Asks:     ItemLinks{Items: 2, Links: 1},
	}
	shapes := []Shape{shape}
	if refusal := shapesRefusal(shapes); refusal != "" {
		t.Fatalf("the zero-current-block shape is refused: %s", refusal)
	}
	database := storetest.Open(t)
	report, err := seed(t.Context(), database, nil, shapes)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Mismatches) != 0 {
		t.Fatalf("the seed does not match the accepted shape: %v", report.Mismatches)
	}
	before, beforeQ := countsInASnapshot(t, database, shape.Key)
	if failures := armFailures(before, shape, newOwnedCounts(shapes)); len(failures) != 0 {
		t.Fatalf("before reindex: %v", failures)
	}
	if beforeQ != 3 {
		t.Fatalf("before reindex Q(NULL) = %d, want 3 current block links", beforeQ)
	}
	if before["mentions"] != 3 || shapeLinks(shape) != 3 {
		t.Fatalf("the seed holds %d refs mentions and shapeLinks reports %d, want 3 each", before["mentions"], shapeLinks(shape))
	}

	drainTheReindexQueues(t, database)
	after, afterQ := countsInASnapshot(t, database, shape.Key)
	if after["mentions"] != before["mentions"] {
		t.Errorf("after reindex refs mentions = %d, before = %d", after["mentions"], before["mentions"])
	}
	for _, arm := range []string{"comment_block_links", "message_block_links", "ask_block_links"} {
		if after[arm] != before[arm] {
			t.Errorf("after reindex %s = %d, before = %d, want 1", arm, after[arm], before[arm])
		}
	}
	if afterQ != beforeQ {
		t.Errorf("after reindex Q(NULL) = %d, before = %d, want 3", afterQ, beforeQ)
	}
	t.Logf("current block links before/after reindex: comments %d/%d, messages %d/%d, asks %d/%d; Q(NULL) %d/%d; refs mentions %d/%d",
		before["comment_block_links"], after["comment_block_links"],
		before["message_block_links"], after["message_block_links"],
		before["ask_block_links"], after["ask_block_links"],
		beforeQ, afterQ, before["mentions"], after["mentions"])
}

const (
	drainListed = 500
	drainPasses = 20
)

var seedOrigins = text.NewOrigins("https://dispatch.example")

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

func countsInASnapshot(t *testing.T, database *store.Store, key string) (map[string]int64, int) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the snapshot of %s: %v", key, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	counts, err := readIssueCounts(ctx, tx, key)
	if err != nil {
		t.Fatal(err)
	}
	return counts, refstest.BacklinkCount(t, tx, key, nil)
}

func armFailures(counts map[string]int64, shape Shape, owned ownedCounts) []string {
	return countMismatches(shape.Key, counts, wantCounts(shape, owned))
}

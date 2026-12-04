//go:build !race

// What an agent edit's index allocates (dispatch://INFRA-7453, section 9, index_alloc_test.go).
// The race build must not compile this: the detector's shadow memory and its instrumented
// allocations change the bytes an operation reports, so the measurement would say nothing about
// the index pass, and nothing here exercises concurrency for the detector to catch
// (docs/upload_memory_test.go gives the same reason for its own build tag).
//
// This is a test of new behaviour: it runs in both trees and fails at the base on its first row,
// the allocation row, through failAsExpectedAtBase (edit_cost_helpers_test.go), since the base's
// index pass reads every stored row of the document. It reads no recorder.

package docs

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// editIndexAllocBudget is how far apart the two documents' index operations may allocate: 64 KiB,
// the plan's bound. An index whose cost is its change allocates the same for both; one that reads
// every stored row allocates in proportion to the document.
const editIndexAllocBudget = 64 << 10

// editIndexAllocSizes are the two documents the rows measure on: the same edit and the same
// mentions, with 100 untouched paragraphs beside them and with 10,000.
var editIndexAllocSizes = []int{100, 10_000}

// editIndexAllocAttempts is how many times each measurement runs; the least of them is the
// operation's cost (editCostAllocated).
const editIndexAllocAttempts = 2

// An agent edit's index allocates in proportion to what the edit changed, not to the document it
// changed it in: the same edit with the same mentions, while the untouched paragraphs grow from
// 100 to 10,000, indexes within editIndexAllocBudget of the same bytes. This is a test of new
// behaviour: at the base, where the index pass reads every stored row of the document, the first
// row fails through the EDITCOST-EXPECTED marker.
//
// Not parallel: it measures allocation.
func TestAnEditsIndexAllocatesInProportion(t *testing.T) {
	warm := map[int]uint64{}
	for _, paragraphs := range editIndexAllocSizes {
		warm[paragraphs] = editIndexAllocMeasure(t, paragraphs, false)
	}
	if grown := editIndexAllocGrowth(warm); grown > editIndexAllocBudget {
		failAsExpectedAtBase(t, "the index allocation", "the warm edit's index",
			"the index of the edit allocates %d bytes over %d untouched paragraphs and %d over %d, %d bytes apart, want them within %d",
			warm[editIndexAllocSizes[1]], editIndexAllocSizes[1], warm[editIndexAllocSizes[0]], editIndexAllocSizes[0], grown, editIndexAllocBudget)
	}

	cold := map[int]uint64{}
	for _, paragraphs := range editIndexAllocSizes {
		cold[paragraphs] = editIndexAllocMeasure(t, paragraphs, true)
	}
	if grown := editIndexAllocGrowth(cold); grown > editIndexAllocBudget {
		t.Errorf("the index of a cold edit allocates %d bytes over %d untouched paragraphs and %d over %d, %d bytes apart, want them within %d",
			cold[editIndexAllocSizes[1]], editIndexAllocSizes[1], cold[editIndexAllocSizes[0]], editIndexAllocSizes[0], grown, editIndexAllocBudget)
	}

	for _, row := range editIndexParentRows() {
		t.Run(row.name, func(t *testing.T) { row.run(t) })
	}

	editIndexLayoutSources(t)
	editIndexWonFence(t)
}

// editIndexAllocGrowth is how much more the larger document's index allocated than the smaller
// one's; a smaller larger document is no growth.
func editIndexAllocGrowth(measured map[int]uint64) uint64 {
	small, large := measured[editIndexAllocSizes[0]], measured[editIndexAllocSizes[1]]
	if large <= small {
		return 0
	}
	return large - small
}

// editIndexAllocMeasure is what the index operation of one edit allocates on a document holding
// paragraphs untouched paragraphs beside the two that mention a target: the pass from
// planBlockIndex through the rows it writes (indexRenderedVersion), measured on the version the
// edit wrote, after the document's first indexing has filled the index's state. The pass runs in
// a transaction of its own, which is rolled back, so each of the attempts measures the same work
// on the same stored rows. With cold, no room of the document is resident while the edit runs.
//
// The edit's own version write leaves its blocks to the reconciliation (blockIndexBound), so the
// measured pass is the only index of that version and the measurement holds nothing of the
// write.
func editIndexAllocMeasure(t *testing.T, paragraphs int, cold bool) uint64 {
	t.Helper()
	f := newEditIndexFixture(t)
	artifactID := f.document(t, editIndexAllocDocument(paragraphs))
	if cold {
		closeDocumentRoom(t, f.service, artifactID)
	}
	stand := editIndexAllocStandOn(t, f, artifactID, paragraphs)
	return editCostAllocated(editIndexAllocAttempts, func() {
		stand.inTransaction(t, func(ctx context.Context, tx pgx.Tx) { stand.index(t, ctx, tx) })
	})
}

// editIndexAllocStand is the stored work one measured index pass runs over: the version the edit
// wrote, the markdown and the blocks that version holds, and the fixture whose database and
// service hold them. The row above and BenchmarkAnEditsIndex stand on the same one, so what the
// benchmark times is the pass the row measures the allocation of.
type editIndexAllocStand struct {
	fixture    *editIndexFixture
	artifactID string
	// paragraphs is how many untouched paragraphs the document holds, which is how a failure
	// names the document it ran on.
	paragraphs int
	version    int
	versionAt  time.Time
	markdown   string
	blocks     []model.ArtifactBlock
}

// editIndexAllocStandOn makes on f's document the one edit the measurement is of, and reads back
// what the measured pass is given: the markdown and the blocks of the version that edit wrote
// (TextWithBlocks) and that version with the time it was written at (editIndexLatestVersion).
// The edit is made with the write's block bound at 0, which leaves its blocks to the
// reconciliation (blockIndexBound), so the measured pass is the only index of that version and
// the measurement holds nothing of the write.
func editIndexAllocStandOn(tb testing.TB, f *editIndexFixture, artifactID string, paragraphs int) editIndexAllocStand {
	tb.Helper()
	bound := f.service.blockIndexBound
	f.service.blockIndexBound = 0
	if _, err := editCostApply(f.service, artifactID, []model.EditOp{
		{Op: "replace", Find: "Alpha paragraph cites", With: "Alpha paragraph now cites"},
	}, nil); err != nil {
		tb.Fatalf("the edit of the %d-paragraph document: %v", paragraphs, err)
	}
	f.service.blockIndexBound = bound
	markdown, blocks, err := f.service.TextWithBlocks(context.Background(), artifactID)
	if err != nil {
		tb.Fatalf("read the %d-paragraph document: %v", paragraphs, err)
	}
	version, versionAt := editIndexLatestVersion(tb, f, artifactID)
	return editIndexAllocStand{
		fixture: f, artifactID: artifactID, paragraphs: paragraphs,
		version: version, versionAt: versionAt, markdown: markdown, blocks: blocks,
	}
}

// inTransaction runs run in a transaction of its own, which is rolled back: every run of it does
// the same work on the same stored rows, whether it is one of the row's attempts or one of the
// benchmark's iterations.
func (stand editIndexAllocStand) inTransaction(tb testing.TB, run func(ctx context.Context, tx pgx.Tx)) {
	tb.Helper()
	ctx := context.Background()
	tx, err := stand.fixture.database.Pool.Begin(ctx)
	if err != nil {
		tb.Fatalf("begin the measured index of the %d-paragraph document: %v", stand.paragraphs, err)
	}
	defer tx.Rollback(ctx)
	run(ctx, tx)
}

// index is the measured pass: indexRenderedVersion over the version the edit wrote, given that
// version's markdown and blocks and no rendering of its own, which is the pass from
// planBlockIndex through the rows it writes.
func (stand editIndexAllocStand) index(tb testing.TB, ctx context.Context, tx pgx.Tx) {
	tb.Helper()
	if _, _, err := stand.fixture.service.indexRenderedVersion(ctx, tx, stand.artifactID, stand.version, stand.versionAt, stand.markdown, stand.blocks, nil); err != nil {
		tb.Fatalf("index version %d of the %d-paragraph document: %v", stand.version, stand.paragraphs, err)
	}
}

// derive is the stream the measured pass makes of the document's stored document_blocks rows,
// timed on its own: refs.DeriveBlockIndex over the version's markdown and blocks, called as
// versionBlockIndex calls it for this pass, with what an earlier indexing of the transaction
// queued, which a transaction of its own holds none of (queueFor finds no ledger on it). The
// pass reaches that call because it holds the version's blocks and reads nothing whole
// (indexRenderedVersion's whole is false and the version has blocks), so this is the residual
// indexed range scan of the document's rows a version write still runs
// (dispatch://INFRA-7453/comment/dbb4cd79-5c6f-4233-9b7d-cf887df47a01).
//
// It runs in the pass's own transaction and before the pass, so the stream and the index after
// it read the very same stored rows. The index then streams them again, over the permutation
// buffer this stream handed back (refs' blockIDOrders), which is why the stream is timed here
// and left out of what the iteration reports allocating (b.StopTimer around it).
func (stand editIndexAllocStand) derive(tb testing.TB, ctx context.Context, tx pgx.Tx) time.Duration {
	tb.Helper()
	started := time.Now()
	_, err := refs.DeriveBlockIndex(ctx, tx, stand.artifactID, stand.markdown, stand.blocks, refs.BlockIndex{})
	streamed := time.Since(started)
	if err != nil {
		tb.Fatalf("stream the stored blocks of the %d-paragraph document: %v", stand.paragraphs, err)
	}
	return streamed
}

// BenchmarkAnEditsIndex is the time of the pass TestAnEditsIndexAllocatesInProportion measures
// the allocation of: one agent edit's index of the version it wrote (indexRenderedVersion), on
// the same document with 100 untouched paragraphs beside the edited ones and with 10,000. Every
// iteration runs that pass in a transaction of its own which is rolled back, so each of them
// does the same work on the same stored rows.
//
// Beside ns/op and B/op it reports scan-ms/op: the time of the stream alone (derive), the
// indexed range scan of the document's document_blocks rows a version write still runs after
// this issue, which the handoff and the pull request body name with its time at 10,000 blocks
// (dispatch://INFRA-7453/comment/dbb4cd79-5c6f-4233-9b7d-cf887df47a01).
//
// Each size's document is seeded by the first call of its sub-benchmark and kept for the later
// ones, outside the timer (b.ResetTimer after it): the framework calls that sub-benchmark again
// for the iteration count it settles on and once per -count, while seeding and indexing 10,000
// paragraphs costs far more than the pass measured over them. The fixture's cleanups are held
// back to the end of that sub-benchmark's last run, as BenchmarkRoomLoad holds its own fixture's
// (room_load_bench_test.go:45-58, roomLoadFixtureTB). The seeding is the row's own warm set-up -
// newEditIndexFixture, editIndexAllocDocument and editIndexAllocStandOn - so what is timed here
// is the pass the row measures and no other.
func BenchmarkAnEditsIndex(b *testing.B) {
	for _, paragraphs := range editIndexAllocSizes {
		var stand *editIndexAllocStand
		var cleanups []func()
		b.Run(fmt.Sprintf("paragraphs=%d", paragraphs), func(b *testing.B) {
			if stand == nil {
				tb := roomLoadFixtureTB{TB: b, cleanups: &cleanups}
				f := newEditIndexFixture(tb)
				artifactID := f.document(tb, editIndexAllocDocument(paragraphs))
				seeded := editIndexAllocStandOn(tb, f, artifactID, paragraphs)
				stand = &seeded
			}
			var streamed time.Duration
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				stand.inTransaction(b, func(ctx context.Context, tx pgx.Tx) {
					b.StopTimer()
					streamed += stand.derive(b, ctx, tx)
					b.StartTimer()
					stand.index(b, ctx, tx)
				})
			}
			b.StopTimer()
			b.ReportMetric(float64(streamed)/float64(b.N)/float64(time.Millisecond), "scan-ms/op")
		})
		for index := len(cleanups) - 1; index >= 0; index-- {
			cleanups[index]()
		}
	}
}

// editIndexAllocDocument is the measured document: two paragraphs that mention a target, and
// paragraphs untouched paragraphs beside them.
func editIndexAllocDocument(paragraphs int) string {
	var markdown strings.Builder
	markdown.WriteString("Alpha paragraph cites dispatch://CORE-2 and the edit rewrites it.\n\n")
	markdown.WriteString("Bravo paragraph cites dispatch://CORE-2 too and stands untouched.\n")
	for paragraph := range paragraphs {
		fmt.Fprintf(&markdown, "\nUntouched paragraph %d stands where it stood.\n", paragraph)
	}
	return markdown.String()
}

// editIndexParentRows are the cold rows of the parent placement: a block moved between
// containers, one moved out to the top level and one moved into a container, each with no block's
// text changed, whose rows and tuples the edit's index must leave as the whole pass leaves them.
// They are rows of editIndexRow (index_test.go), run here with no resident room.
func editIndexParentRows() []editIndexRow {
	var rows []editIndexRow
	for _, row := range editIndexRows() {
		switch row.name {
		case "a block moved between containers", "a nested block moved out to the top level", "a top-level block moved into a container":
			row.name = "cold, " + row.name
			row.cold = true
			rows = append(rows, row)
		}
	}
	return rows
}

// editIndexLayoutSources holds the index of one version to one answer whichever rendering it
// reads its blocks' code contexts from (docs' versionLayout): the layout of the version write's
// own rendering, the layout the document's room holds while that room holds the very markdown
// the version holds, and no layout at all, which leaves the scan to read the markdown itself.
// Each of the three indexes a copy of one document, and its rows and tuples are compared with
// the copy a pass holding no rendering indexed (editIndexSame), which is the whole index of the
// same version.
//
// A room standing at another text than the version is the fourth row: that room's rendering
// records the blocks of a text the version does not hold, so the index takes none of it
// (editIndexLayoutRoomAhead) and reads the version's own markdown instead, which answers the
// mentions a reading of the whole of it answers.
func editIndexLayoutSources(t *testing.T) {
	t.Helper()
	f := newEditIndexFixture(t)
	baseline := f.document(t, editIndexLayoutDocument)
	editIndexLayoutIndex(t, f, baseline, editIndexLayoutNone)
	for _, row := range []struct {
		name  string
		index func(t *testing.T, f *editIndexFixture, artifactID string)
	}{
		{"the write's own rendering", editIndexLayoutWrite},
		{"the room's rendering state", editIndexLayoutRoom},
	} {
		t.Run(row.name, func(t *testing.T) {
			artifactID := f.document(t, editIndexLayoutDocument)
			editIndexLayoutIndex(t, f, artifactID, row.index)
			editIndexSame(t, f.database, artifactID, baseline)
		})
	}
	t.Run("a room standing at another text", func(t *testing.T) {
		editIndexLayoutRoomAhead(t, f, f.document(t, editIndexLayoutDocument))
	})
}

// editIndexLayoutDocument is the document the layout rows edit: two paragraphs that mention a
// target, a fenced code block that writes one where no mention stands, since what a block-local
// scan must carry across a block is the code a block before it opened, and a paragraph after it
// whose own mention is no code.
const editIndexLayoutDocument = "Alpha paragraph cites dispatch://CORE-2 and the edit rewrites it.\n\n" +
	"Bravo paragraph cites dispatch://CORE-2 too and stands untouched.\n\n" +
	"```text\nA fenced line citing dispatch://CORE-1 in code.\n```\n\n" +
	"Charlie paragraph cites dispatch://CORE-1 and closes the document.\n"

// editIndexLayoutEdit is the one edit every layout row makes.
func editIndexLayoutEdit() []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: "Alpha paragraph cites", With: "Alpha paragraph now cites"}}
}

// editIndexLayoutIndex runs one row's edit and index on one copy of the document and leaves
// every pass it owes settled.
func editIndexLayoutIndex(t *testing.T, f *editIndexFixture, artifactID string, index func(t *testing.T, f *editIndexFixture, artifactID string)) {
	t.Helper()
	index(t, f, artifactID)
	for range 4 {
		if tick := reconcileBlockIndex(t, f.service, ""); tick.Documents == 0 {
			break
		}
	}
}

// editIndexLayoutWrite indexes the edit's version in the write's own request, which hands the
// index the layout of the rendering that wrote the version (indexDocument).
func editIndexLayoutWrite(t *testing.T, f *editIndexFixture, artifactID string) {
	t.Helper()
	if _, err := editCostApply(f.service, artifactID, editIndexLayoutEdit(), nil); err != nil {
		t.Fatalf("the edit of %s: %v", artifactID, err)
	}
}

// editIndexLayoutRoom leaves the document owed its block index before the edit, so the edit
// hands its blocks to the pass after the commit (indexDocument's owed gate), and that pass
// indexes the version with no rendering of its own while the document's room is resident and
// holds the very markdown the version holds.
func editIndexLayoutRoom(t *testing.T, f *editIndexFixture, artifactID string) {
	t.Helper()
	editIndexLayoutOwe(t, f, artifactID)
	editIndexLayoutWrite(t, f, artifactID)
}

// editIndexLayoutNone is editIndexLayoutRoom with no room of the document resident when the pass
// runs, which leaves it no layout at all.
func editIndexLayoutNone(t *testing.T, f *editIndexFixture, artifactID string) {
	t.Helper()
	editIndexLayoutRoom(t, f, artifactID)
	closeDocumentRoom(t, f.service, artifactID)
}

// editIndexLayoutRoomAhead holds a version whose index runs while the document's room stands at
// another text: the agent's edit, then a browser commit the room takes and no version holds. The
// index of that version must take none of the room's rendering, whose records are the browser's
// text's, and the mentions it resolves must be the mentions a reading of the whole of the
// version's own markdown finds - the same references, at the same offsets, each in or out of
// code as the whole reading reads it.
func editIndexLayoutRoomAhead(t *testing.T, f *editIndexFixture, artifactID string) {
	t.Helper()
	ctx := context.Background()
	editIndexLayoutWrite(t, f, artifactID)
	markdown, blocks, err := f.service.TextWithBlocks(ctx, artifactID)
	if err != nil {
		t.Fatalf("read %s: %v", artifactID, err)
	}
	editIndexBrowserEdit(t, f, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[1].Children[0].Text = "Bravo paragraph cites dispatch://CORE-2 as the browser left it."
		return tree
	})
	if layout := f.service.versionLayout(artifactID, markdown, nil); layout != nil {
		t.Errorf("the index of %s took the rendering of a room standing at another text", artifactID)
	}
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the index of %s: %v", artifactID, err)
	}
	defer tx.Rollback(ctx)
	index, err := f.service.versionBlockIndex(ctx, tx, artifactID, markdown, blocks, false)
	if err != nil {
		t.Fatalf("read the block index of %s: %v", artifactID, err)
	}
	held, err := versionHeldTargets(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("read the edges of %s: %v", artifactID, err)
	}
	reader := refs.NewReader(ctx, tx, editCostActor, "artifact", artifactID, f.service.origins)
	derived := f.service.versionMentions(reader, markdown, blocks, index, held, f.service.versionLayout(artifactID, markdown, nil))
	whole := reader.Mentions(markdown)
	if !reflect.DeepEqual(derived, whole) {
		t.Errorf("the index of %s resolved\n  %+v\nwhile a reading of its whole markdown finds\n  %+v", artifactID, derived, whole)
	}
}

// editIndexLayoutOwe leaves the document owing its block index to a pass after the commit, as a
// version past the write's bound leaves it (oweDocumentIndex, editIndexOwedIndexEdit).
func editIndexLayoutOwe(t *testing.T, f *editIndexFixture, artifactID string) {
	t.Helper()
	if err := oweDocumentIndex(context.Background(), f.database.Pool, artifactID, refs.BlockIndexMarkingRule); err != nil {
		t.Fatalf("leave the index of %s owed: %v", artifactID, err)
	}
}

// editIndexWonFence holds the index that writes a version's blocks to the same bound: the rows
// the measured passes above leave to the pass that wrote them - the edit's own write indexed its
// version, so a pass over that version again loses the revision fence and writes nothing - are
// written here, by a pass that wins it. What such a pass states of a document's blocks, their
// rows, their nodes, where each one sits and the links each holds, is the work of the blocks the
// version changed and of no others, so the two documents' passes allocate within
// editIndexAllocBudget of each other as the measured passes above do.
func editIndexWonFence(t *testing.T) {
	t.Helper()
	measured := map[int]uint64{}
	for _, paragraphs := range editIndexAllocSizes {
		measured[paragraphs] = editIndexWonFenceMeasure(t, paragraphs)
	}
	if grown := editIndexAllocGrowth(measured); grown > editIndexAllocBudget {
		t.Errorf("the index of an edit that writes its version's blocks allocates %d bytes over %d untouched paragraphs and %d over %d, %d bytes apart, want them within %d",
			measured[editIndexAllocSizes[1]], editIndexAllocSizes[1], measured[editIndexAllocSizes[0]], editIndexAllocSizes[0], grown, editIndexAllocBudget)
	}
}

// editIndexWonFenceMeasure is editIndexAllocMeasure for a pass that wins the revision fence and
// writes what it plans: the document is left owing its block index after the edit
// (oweDocumentIndex), which is the state a version past the write's bound, a re-index and the
// backfill leave, so the pass measured here indexes the edited version rather than standing
// behind the write that indexed it already. Each attempt runs in a transaction of its own, which
// is rolled back, so every one of them writes the same rows over the same stored ones, and each
// reads back the version it recorded there: a pass that lost the fence writes nothing, and would
// leave this row measuring no index at all.
func editIndexWonFenceMeasure(t *testing.T, paragraphs int) uint64 {
	t.Helper()
	f := newEditIndexFixture(t)
	artifactID := f.document(t, editIndexAllocDocument(paragraphs))
	if _, err := editCostApply(f.service, artifactID, []model.EditOp{
		{Op: "replace", Find: "Alpha paragraph cites", With: "Alpha paragraph now cites"},
	}, nil); err != nil {
		t.Fatalf("the edit of the %d-paragraph document: %v", paragraphs, err)
	}
	editIndexLayoutOwe(t, f, artifactID)
	markdown, blocks, err := f.service.TextWithBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the %d-paragraph document: %v", paragraphs, err)
	}
	version, versionAt := editIndexLatestVersion(t, f, artifactID)
	index := func() {
		ctx := context.Background()
		tx, err := f.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the measured index of the %d-paragraph document: %v", paragraphs, err)
		}
		defer tx.Rollback(ctx)
		if _, _, err := f.service.indexRenderedVersion(ctx, tx, artifactID, version, versionAt, markdown, blocks, nil); err != nil {
			t.Fatalf("index version %d of the %d-paragraph document: %v", version, paragraphs, err)
		}
		var indexed bool
		if err := tx.QueryRow(ctx, `
			select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = $2)
		`, artifactID, version).Scan(&indexed); err != nil {
			t.Fatalf("read what the measured index of the %d-paragraph document wrote: %v", paragraphs, err)
		}
		if !indexed {
			t.Fatalf("the measured index of version %d of the %d-paragraph document recorded no version: it lost the revision fence and wrote nothing",
				version, paragraphs)
		}
	}
	index()
	return editCostAllocated(editIndexAllocAttempts, index)
}

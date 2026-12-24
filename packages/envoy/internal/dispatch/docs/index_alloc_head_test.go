//go:build !race

// Index benchmarks and fixtures that directly name refs.DeriveBlockIndex and the service's
// version-index helpers. job.sh lists this file in copySkipped because a comparison checkout
// may lack those symbols or accept only *testing.T in fixture helpers.
//
// The file also checks batched issue resolution with TestAnIndexResolvesAllScannedIssueKeysInOneRead.
// Its !race tag keeps the allocation measurements free of detector instrumentation, as
// index_alloc_test.go explains.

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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Add the room-ahead row to the layout-source measurement when this file is linked.
func init() {
	editIndexLayoutRoomAheadRow = editIndexLayoutRoomAhead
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
	markdown, artifactBlocks, err := f.service.TextWithBlocks(ctx, artifactID)
	if err != nil {
		t.Fatalf("read %s: %v", artifactID, err)
	}
	blocks := blockOffsetsOf(artifactBlocks)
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
	defer func() { _ = tx.Rollback(ctx) }()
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

// derive is the stream the measured pass makes of the document's stored document_blocks rows,
// timed on its own: refs.DeriveBlockIndex over the version's markdown and blocks, called as
// versionBlockIndex calls it for this pass, with what an earlier indexing of the transaction
// queued, which a transaction of its own holds none of (queueFor finds no ledger on it). The
// pass reaches that call because it holds the version's blocks and reads nothing whole
// (indexRenderedVersion's whole is false and the version has blocks), so this is the residual
// indexed range scan of the document's rows a version write still runs.
//
// It runs in the pass's own transaction and before the pass, so the stream and the index after
// it read the very same stored rows. The index then streams them again, over the permutation
// buffer this stream handed back (refs' blockIDOrders), which is why the stream is timed here
// and left out of what the iteration reports allocating (b.StopTimer around it).
func (stand editIndexAllocStand) derive(tb testing.TB, ctx context.Context, tx pgx.Tx) time.Duration {
	tb.Helper()
	started := time.Now()
	_, err := refs.DeriveBlockIndex(ctx, tx, stand.artifactID, stand.markdown, stand.offsets, refs.BlockIndex{})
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
// Beside ns/op and B/op it reports scan-ms/op, timing the indexed document_blocks range scan
// separately from the rest of the indexing pass.
//
// Each size's document is seeded by the first call of its sub-benchmark and kept for the later
// ones, outside the timer (b.ResetTimer after it): the framework calls that sub-benchmark again
// for the iteration count it settles on and once per -count, while seeding and indexing 10,000
// paragraphs costs far more than the pass measured over them. The fixture's cleanups are held
// back to the end of that sub-benchmark's last run, as roomLoadFixtureTB does for BenchmarkRoomLoad.
// The seeding is the row's own warm set-up -
// newEditIndexFixtureTB, editIndexAllocDocument and editIndexAllocStandOn - so what is timed here
// is the pass the row measures and no other.
func BenchmarkAnEditsIndex(b *testing.B) {
	for _, paragraphs := range editIndexAllocSizes {
		var stand *editIndexAllocStand
		var cleanups []func()
		b.Run(fmt.Sprintf("paragraphs=%d", paragraphs), func(b *testing.B) {
			if stand == nil {
				tb := roomLoadFixtureTB{TB: b, cleanups: &cleanups}
				f := newEditIndexFixtureTB(tb)
				artifactID := f.documentTB(tb, editIndexAllocDocument(paragraphs))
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

// newEditIndexFixtureTB is the benchmark form of newEditIndexFixture. It stays in the
// copySkipped file because comparison checkouts can require *testing.T, not testing.TB.
func newEditIndexFixtureTB(tb testing.TB) *editIndexFixture {
	tb.Helper()
	database := storetest.Open(tb)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('CORE-2', 'CORE', 2, 'Two', '{"kind":"user","id":"alice"}', 'V');
	`); err != nil {
		tb.Fatalf("seed project CORE: %v", err)
	}
	service := newTestServiceOn(tb, database)
	service.settle = stagedAhead
	return &editIndexFixture{database: database, service: service}
}

// documentTB is (*editIndexFixture).document (index_test.go) for a benchmark: it seeds one copy
// of markdown, writes its version 1 as a build with no block index writes it, and leaves that
// version to the reconciliation, which indexes it whole, so the benchmark's document stands where
// the row's own documents stand before an edit. It shares newEditIndexFixtureTB's copySkipped
// placement because reconcileBlockIndex can require *testing.T in a comparison checkout.
func (f *editIndexFixture) documentTB(tb testing.TB, markdown string) string {
	tb.Helper()
	f.documents++
	minted := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		minted++
		return fmt.Sprintf("b-%08d", minted)
	})
	if err != nil {
		tb.Fatalf("parse the row's document: %v", err)
	}
	update, err := encodeDocumentTree(tree)
	if err != nil {
		tb.Fatalf("encode the row's document: %v", err)
	}
	var artifactID string
	if err := f.database.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', $1, 'index.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, fmt.Sprintf("index-%d", f.documents)).Scan(&artifactID); err != nil {
		tb.Fatalf("create the row's document: %v", err)
	}
	if _, err := NewPgVersioned(f.database).AppendUpdate(context.Background(), artifactID, update); err != nil {
		tb.Fatalf("store the row's document: %v", err)
	}
	stored, err := documentMarkdown(tree)
	if err != nil {
		tb.Fatalf("render the row's document: %v", err)
	}
	if _, err := f.database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, artifactID, stored); err != nil {
		tb.Fatalf("write version 1 of the row's document: %v", err)
	}
	// The whole arm of (*editIndexFixture).indexing with a write that does nothing: the version
	// above is owed its block index, and the reconciliation indexes it from a whole render.
	for range 4 {
		if tick := reconcileBlockIndex(tb, f.service, ""); tick.Documents == 0 {
			break
		}
	}
	return artifactID
}

type indexIssueReads struct {
	store.Queryer
	queries int
}

func (q *indexIssueReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "select key from issues where key = any") {
		q.queries++
	}
	return q.Queryer.Query(ctx, sql, args...)
}

func TestAnIndexResolvesAllScannedIssueKeysInOneRead(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		for _, withLayout := range []bool{false, true} {
			name := "markdown"
			if withLayout {
				name = "layout"
			}
			if missing {
				name += "/missing-key"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := newEditIndexFixture(t)
				body := "CORE-1 opens the document.\n\nCORE-2 follows in another block.\n\n~~~text\nCORE-1 and CORE-2 in a code fence.\n~~~\n\n`CORE-2` and `dispatch://CORE-1` are in code spans.\n"
				if missing {
					body += "\nCORE-999 does not exist, but dispatch://CORE-999 is still a reference.\n"
				}
				tree, err := pmdoc.Parse(body)
				if err != nil {
					t.Fatal(err)
				}
				pmdoc.EnsureBlockIDs(tree)
				markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
				if err != nil {
					t.Fatal(err)
				}
				// The layout scan starts each block from the state measured records hold
				// (pmdoc.Layout.MentionsIn); a render measures none.
				if err := layout.MeasureBlocks(markdown, func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil }); err != nil {
					t.Fatal(err)
				}
				scan := make([]int, len(offsets))
				for at := range scan {
					scan[at] = at
				}
				read := scannedBlocks(markdown, offsets, scan)
				ctx := context.Background()
				writer := model.Actor{Kind: "user", ID: "alice"}
				want := refs.NewReader(ctx, f.database.Pool, writer, "artifact", "", f.service.origins).Mentions(markdown)
				q := &indexIssueReads{Queryer: f.database.Pool}
				reader := refs.NewReader(ctx, q, writer, "artifact", "", f.service.origins)
				got, ok := markdownMentions(reader, markdown, read.blocks)
				if withLayout {
					q.queries = 0
					reader = refs.NewReader(ctx, q, writer, "artifact", "", f.service.origins)
					got, ok = layoutMentions(reader, layout, markdown, f.service.origins, read.blocks)
				}
				if !ok || !reflect.DeepEqual(got, want) {
					t.Fatalf("block scan = %#v, %t; whole scan = %#v", got, ok, want)
				}
				if q.queries != 1 {
					t.Fatalf("the scanned blocks made %d issue reads, want one batched read", q.queries)
				}
				inCode, inProse := false, false
				for _, mention := range got {
					inCode = inCode || mention.InCode
					inProse = inProse || !mention.InCode
				}
				if !inCode || !inProse {
					t.Fatal("the fixture did not exercise both code contexts")
				}
			})
		}
	}
}

// A layout whose records are not measured holds no state a block scan starts each block from
// (pmdoc.Layout.MentionsIn), so its scan answers false before it allocates anything: the markdown
// scan that follows it is the version's one scan of the blocks that write a reference.
//
//nolint:paralleltest // testing.AllocsPerRun panics during a parallel test.
func TestAnUnmeasuredLayoutsMentionScanAllocatesNothing(t *testing.T) {
	tree, err := pmdoc.Parse("CORE-1 opens the document.\n\nCORE-2 follows in another block.\n")
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	if layout.BlocksMeasured() {
		t.Fatal("the render measured its blocks: the test reads nothing of an unmeasured layout")
	}
	read := scannedBlocks(markdown, offsets, []int{0, 1})
	reader := refs.NewReader(context.Background(), nil, model.Actor{Kind: "user", ID: "alice"}, "artifact", "", text.Origins{})
	var ok bool
	allocations := testing.AllocsPerRun(10, func() {
		_, ok = layoutMentions(reader, layout, markdown, text.Origins{}, read.blocks)
	})
	if ok || allocations != 0 {
		t.Errorf("the scan of an unmeasured layout answers %t after %v allocations, want false after none", ok, allocations)
	}
}

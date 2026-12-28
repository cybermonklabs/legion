package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// The rows that seed a version's totals (seedVersionTotals) store them in this tree, whose versions
// hold totals, and the rows that need a rendering with none (BenchmarkAgentEdit's owed rows) drop
// them here.
func init() {
	seedTreeTotals = storeTreeTotals
	dropTreeTotals = deleteTreeTotals
}

func deleteTreeTotals(tb testing.TB, pool *store.Pool, artifactID string) error {
	tb.Helper()
	_, err := pool.Exec(context.Background(), `delete from document_version_totals where artifact_id = $1`, artifactID)
	return err
}

// The key a version's totals are stored and read under is the SHA-256 of a rendering of any size,
// summed with no copy of the rendering: an edit sums the rendering it starts from and the one it
// writes, and a copy of each would be a document's worth of bytes per edit.
//
//nolint:paralleltest // it measures what the whole process allocates (runtime.MemStats.TotalAlloc).
func TestMarkdownSumCopiesNoRendering(t *testing.T) {
	markdown := strings.Repeat("A paragraph of the document.\n\n", 1<<15)
	want := sha256.Sum256([]byte(markdown))
	if got := markdownSum(markdown); got != hex.EncodeToString(want[:]) {
		t.Fatalf("markdownSum = %s, want %x", got, want)
	}
	const runs = 8
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for range runs {
		markdownSum(markdown)
	}
	runtime.ReadMemStats(&after)
	if perSum := (after.TotalAlloc - before.TotalAlloc) / runs; perSum > 1024 {
		t.Errorf("markdownSum of %d bytes allocates %d bytes, want at most 1 KiB: the rendering is copied", len(markdown), perSum)
	}
}

// measuredTotalsOf is the rendering of the document service holds of artifactID and the totals a
// measure of every one of its blocks sums to (totalsOfTree).
func measuredTotalsOf(tb testing.TB, service *Service, artifactID string) (string, pmdoc.DocumentTotals) {
	tb.Helper()
	tree, err := serviceTree(service, artifactID)
	if err != nil {
		tb.Fatalf("read document %s: %v", artifactID, err)
	}
	return totalsOfTree(tb, tree)
}

// totalsOfTree is the rendering of tree and the totals a measure of every one of its blocks sums
// to: what an edit that met that rendering with no stored totals would measure, and what the
// version an edit leaves it at must store.
func totalsOfTree(tb testing.TB, tree *pmdoc.Node) (string, pmdoc.DocumentTotals) {
	tb.Helper()
	markdown, totals, err := measureTreeTotals(tree)
	if err != nil {
		tb.Fatal(err)
	}
	return markdown, totals
}

// measureTreeTotals is the rendering of tree and the totals of its blocks as
// pmdoc.Layout.WithMeasuredTotals measures them, and the error a rendering the measure refuses
// answers: one whose blocks do not read as their own bytes, where an index pass stores nothing
// (recordVersionTotals).
func measureTreeTotals(tree *pmdoc.Node) (string, pmdoc.DocumentTotals, error) {
	markdown, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		return "", pmdoc.DocumentTotals{}, fmt.Errorf("render the document: %w", err)
	}
	measured, err := layout.WithMeasuredTotals(markdown, func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil })
	if err != nil {
		return "", pmdoc.DocumentTotals{}, fmt.Errorf("measure the document: %w", err)
	}
	totals, held := measured.DocumentTotals()
	if !held {
		return "", pmdoc.DocumentTotals{}, errors.New("the measured layout holds no totals")
	}
	return markdown, totals, nil
}

// storeTreeTotals stores the totals of tree's rendering as artifactID's (storeTotalsRow), and
// answers the refusal of a rendering the measure refuses (measureTreeTotals), storing nothing.
func storeTreeTotals(tb testing.TB, pool *store.Pool, artifactID string, tree *pmdoc.Node) error {
	tb.Helper()
	markdown, totals, err := measureTreeTotals(tree)
	if err != nil {
		return err
	}
	storeTotalsRow(tb, pool, artifactID, markdown, totals)
	return nil
}

// storeTotalsRow stores totals as the totals of artifactID's rendering markdown, as
// storeVersionTotals stores them, under the document's newest version.
func storeTotalsRow(tb testing.TB, pool interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, artifactID, markdown string, totals pmdoc.DocumentTotals) {
	tb.Helper()
	raw, err := json.Marshal(totals)
	if err != nil {
		tb.Fatalf("encode the totals of document %s: %v", artifactID, err)
	}
	schema := pmdoc.CurrentSchemaContext()
	identity := schema.Identity()
	if _, err := pool.Exec(context.Background(), `
		insert into document_version_totals (artifact_id, markdown_sha256, schema_version, schema_context, renderer_version, version, totals)
		values ($1, $2, $3, $4, $5, (select coalesce(max(number), 0) from artifact_versions where artifact_id = $1), $6)
		on conflict (artifact_id, markdown_sha256, schema_version, schema_context, renderer_version) do update set totals = excluded.totals`,
		artifactID, markdownSum(markdown), schema.Version(), identity[:], pmdoc.RendererVersion, raw); err != nil {
		tb.Fatalf("store the totals of document %s: %v", artifactID, err)
	}
}

// storedTotals is the totals document_version_totals holds of artifactID's rendering markdown, and
// false where it holds none.
func storedTotals(tb testing.TB, service *Service, artifactID, markdown string) (pmdoc.DocumentTotals, bool) {
	tb.Helper()
	var raw []byte
	schema := pmdoc.CurrentSchemaContext()
	identity := schema.Identity()
	err := service.store.Pool.QueryRow(context.Background(), `
		select totals from document_version_totals
		where artifact_id = $1 and markdown_sha256 = $2 and schema_version = $3 and schema_context = $4 and renderer_version = $5`,
		artifactID, markdownSum(markdown), schema.Version(), identity[:], pmdoc.RendererVersion).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return pmdoc.DocumentTotals{}, false
	}
	if err != nil {
		tb.Fatalf("read the stored totals of document %s: %v", artifactID, err)
	}
	var totals pmdoc.DocumentTotals
	if err := json.Unmarshal(raw, &totals); err != nil {
		tb.Fatalf("decode the stored totals of document %s: %v", artifactID, err)
	}
	return totals, true
}

// versionTotalsMarkdown is a document the totals tests edit: prose, a task list with one item
// checked, and a table, whose cells the padding totals count.
const versionTotalsMarkdown = "Intro paragraph names the work.\n\n- [ ] draft the plan\n- [x] read the spec\n\n| a | b |\n| --- | --- |\n| 1 | 2 |\n\nTail paragraph closes it.\n"

// versionTotalsRoom is a service holding versionTotalsMarkdown, its seed version indexed and
// stamped with this build's renderer as the edit-work rows stamp theirs (editWorkRow.run).
func versionTotalsRoom(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := editCostRoom(t, versionTotalsMarkdown)
	indexSeededVersion(t, service, artifactID)
	stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	return service, artifactID
}

// An agent edit of a rendering whose totals a version stored reads them rather than measuring a
// block it does not touch, and the version it writes stores the totals of its new rendering: the
// totals it started from, less the block it replaced, plus the block it rendered, which equal what
// a measure of every block of the new rendering sums to. It reads nothing whole.
func TestAnAgentEditStoresTheTotalsOfTheRenderingItWrites(t *testing.T) {
	t.Parallel()
	service, artifactID := versionTotalsRoom(t)
	seedVersionTotals(t, service, artifactID)
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Tail paragraph closes it.", With: "Tail paragraph closes the plan."}}, nil); err != nil {
		t.Fatalf("the edit answered %v, want it taken", err)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's document service records no block work")
	}
	editWorkNoWhole(t, "the edit of a rendering whose totals are stored", work)
	markdown, want := measuredTotalsOf(t, service, artifactID)
	got, stored := storedTotals(t, service, artifactID, markdown)
	if !stored {
		t.Fatalf("the version the edit wrote stored no totals of its rendering %q", markdown)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the edit stored the totals %+v; a measure of every block of its rendering sums to %+v", got, want)
	}
	if want.Tasks != 2 || want.Checked != 1 || want.Padding == 0 && want.ReadSpanless == 0 && want.ReadWritten == 0 && want.Nodes == 0 {
		t.Errorf("the measured totals %+v do not count the fixture's two task items, one checked, and its table: the comparison is of nothing", want)
	}
}

// A cold agent edit of a rendering whose totals a version stored, which reads only the block it
// replaces, stores with its version the schema version the whole render of the document it writes
// needs, though a block it never read holds an element of a later version than every block it
// read: the totals it carries count the blocks needing each version. It reads nothing whole.
func TestACarriedTotalsEditStoresTheWholeRendersSchemaVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := editCostRoom(t, "Intro paragraph names the work.\n\n:::plan_task{#t1 owner=\"ops\" merges=\"true\"}\nShip the plan.\n:::\n\nTail paragraph closes it.\n")
	indexSeededVersion(t, service, artifactID)
	stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	seedVersionTotals(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	var cold, carried bool
	if err := joinedWrite(service, func(ctx context.Context) error {
		outcome, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Intro paragraph names", With: "Intro paragraph states"}}, editCostActor, nil)
		if write := joinedLiveWrite(ctx, artifactID); write != nil && write.pointRendering != nil {
			cold, carried = write.cold, write.pointRendering.layout.HoldsDocumentTotals()
		}
		if err != nil || !outcome.Changed {
			return fmt.Errorf("the edit answered %v, changed %t", err, outcome.Changed)
		}
		_, err = service.SnapshotVersion(ctx, artifactID, editCostActor)
		return err
	}); err != nil {
		t.Fatalf("the edit: %v", err)
	}
	if !cold || !carried {
		t.Fatalf("the edit was cold %t and started from a layout holding carried totals %t; want both", cold, carried)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's document service records no block work")
	}
	editWorkNoWhole(t, "the edit of a rendering whose totals are stored", work)
	tree, err := serviceTree(service, artifactID)
	if err != nil {
		t.Fatalf("read the edited document: %v", err)
	}
	markdown, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatalf("render the edited document whole: %v", err)
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil }); err != nil {
		t.Fatalf("measure the whole render's blocks: %v", err)
	}
	want, err := layout.Since(pmdoc.WholeDocument(tree))
	if err != nil {
		t.Fatalf("the whole render's schema version: %v", err)
	}
	if read := pmdoc.DocumentSince(&pmdoc.Node{Type: tree.Type, Attrs: tree.Attrs, Children: tree.Children[:1]}); read >= want {
		t.Fatalf("the block the edit read needs version %d and the whole document %d: the fixture's unread task raises nothing", read, want)
	}
	var got int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(`+versions.SchemaVersionOf("v")+`, 0) from artifact_versions v
		where v.artifact_id = $1 order by v.number desc limit 1`, artifactID).Scan(&got); err != nil {
		t.Fatalf("read the schema version of the edit's version: %v", err)
	}
	if got != want {
		t.Errorf("the edit's version stores schema version %d; the whole render of its document needs %d", got, want)
	}
}

// A version's write stores its totals and its state as one statement on the batch that inserts the
// version (recordVersionRows): the version an agent edit writes sends one statement that writes
// document_version_totals and document_version_states both, in the round trip that carries the
// version's insert, and the rows it writes are that version's.
func TestAVersionWritesItsTotalsAndStateAsOneStatementOnItsInsertsBatch(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tracer := &statementTracer{}
	traced := storetest.TracedStore(t, database, tracer)
	artifactID := createDocument(t, traced, "# First")
	service := newTestServiceOn(t, traced)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Alpha paragraph holds words.\n\nBravo paragraph.\n")
	since := tracer.mark()
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}, nil); err != nil {
		t.Fatalf("the edit answered %v, want it taken", err)
	}
	rows, beside := 0, 0
	tracer.mu.Lock()
	for _, trip := range tracer.trips[since:] {
		inserts := false
		for _, statement := range trip.statements {
			inserts = inserts || strings.Contains(statement.sql, "insert into artifact_versions")
		}
		for _, statement := range trip.statements {
			totals := strings.Contains(statement.sql, "insert into document_version_totals")
			state := strings.Contains(statement.sql, "insert into document_version_states")
			if !totals && !state {
				continue
			}
			rows++
			if totals && state && inserts {
				beside++
			}
		}
	}
	tracer.mu.Unlock()
	if rows != 1 || beside != 1 {
		t.Fatalf("the edit's version sent %d statements writing its totals or its state, %d of them writing both in the round trip of the version's insert; want one, writing both there", rows, beside)
	}
	var states, totals int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select (select count(*) from document_version_states s where s.artifact_id = v.artifact_id and s.version = v.number),
		       (select count(*) from document_version_totals t where t.artifact_id = v.artifact_id and t.version = v.number)
		  from artifact_versions v where v.artifact_id = $1 order by v.number desc limit 1`, artifactID).Scan(&states, &totals); err != nil {
		t.Fatalf("read the rows of the edit's version: %v", err)
	}
	if states != 1 || totals != 1 {
		t.Fatalf("the edit's version holds %d state rows and %d totals rows, want one of each", states, totals)
	}
}

// An edit of a rendering no version stored totals of - one written before totals were stored -
// meets a version whose block index is owed, since the totals are part of it: it measures every
// block once and indexes its version as an owed index does, counted as one whole path with the
// cause owed index and none other, and the version it writes stores the totals, so the next edit
// of that rendering measures none.
func TestAnEditOfAVersionWithNoTotalsIndexesAsTheOwedIndex(t *testing.T) {
	t.Parallel()
	service, artifactID := versionTotalsRoom(t)
	// A rendering the index pass has not reached yet: no version holds its totals.
	if err := deleteTreeTotals(t, service.store.Pool, artifactID); err != nil {
		t.Fatalf("clear the stored totals of document %s: %v", artifactID, err)
	}
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Intro paragraph names", With: "Intro paragraph states"}}, nil); err != nil {
		t.Fatalf("the first edit answered %v, want it taken", err)
	}
	first, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's document service records no block work")
	}
	// The fixture's edits are cold: the load of the stored document is a whole row of its own.
	owed := 0
	for _, whole := range first.Whole {
		switch whole.Cause {
		case wholeCauseOwedIndex:
			owed++
		case "load":
		default:
			t.Errorf("the first edit, of a version with no stored totals, counted the whole work %+v, want only its load and its owed index", whole)
		}
	}
	if owed != 1 {
		t.Errorf("the first edit, of a version with no stored totals, counted %d whole paths with the cause %q, want one (%+v)", owed, wholeCauseOwedIndex, first.Whole)
	}
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Tail paragraph closes it.", With: "Tail paragraph ends it."}}, nil); err != nil {
		t.Fatalf("the second edit answered %v, want it taken", err)
	}
	second, _ := readBlockWork(t, service)
	editWorkNoWhole(t, "the second edit, of the rendering the first stored the totals of", second)
	markdown, want := measuredTotalsOf(t, service, artifactID)
	if got, stored := storedTotals(t, service, artifactID, markdown); !stored || !reflect.DeepEqual(got, want) {
		t.Errorf("after the second edit the stored totals are %+v (%t); a measure of its rendering sums to %+v", got, stored, want)
	}
}

// A version a browser's commit leads to, written by its settlement, stores the totals of its
// rendering as its index records them (recordVersionTotals), so the agent edit after it measures
// none of its blocks: no whole path with the cause owed index, nor any other.
func TestABrowserSavedVersionStoresTheTotalsTheNextEditReads(t *testing.T) {
	t.Parallel()
	service, artifactID := versionTotalsRoom(t)
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[0].Text = "Intro paragraph the browser rewrote."
		return tree
	})
	settleNow(service, artifactID)
	markdown, want := measuredTotalsOf(t, service, artifactID)
	if got, stored := storedTotals(t, service, artifactID, markdown); !stored || !reflect.DeepEqual(got, want) {
		t.Fatalf("the browser's settled version stored the totals %+v (%t); a measure of its rendering %q sums to %+v", got, stored, markdown, want)
	}
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Tail paragraph closes it.", With: "Tail paragraph ends it."}}, nil); err != nil {
		t.Fatalf("the agent edit answered %v, want it taken", err)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's document service records no block work")
	}
	editWorkNoWhole(t, "the agent edit after the browser's settled version", work)
}

// A version a whole-text write indexes in its own request - a creation's, which a new document's
// upload makes, and a replacement's, which an upload over a document makes - stores the totals of
// its rendering with that index, as the block-index pass stores them with the index it writes, so
// the first agent edit of that rendering counts no owed index.
func TestAWholeTextWriteStoresTheTotalsTheFirstEditReads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		replaced string
	}{
		{"a creation", ""},
		{"a replacement", strings.Replace(versionTotalsMarkdown, "Intro paragraph names", "Intro paragraph states", 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newCreatedDocuments(t)
			artifact, _ := f.create(t, "DOC-1", "totals", versionTotalsMarkdown)
			if row.replaced != "" {
				if err := joinedWrite(f.service, func(ctx context.Context) error {
					_, err := WriteDocumentText(ctx, f.service, artifact.ID, row.replaced, model.Actor{Kind: "user", ID: "alice"}, nil, false, nil)
					return err
				}); err != nil {
					t.Fatalf("replace the text of %s: %v", artifact.ID, err)
				}
			}
			markdown, want := measuredTotalsOf(t, f.service, artifact.ID)
			got, stored := storedTotals(t, f.service, artifact.ID, markdown)
			if !stored {
				t.Errorf("%s's version stored no totals of its rendering %q", row.name, markdown)
			} else if !reflect.DeepEqual(got, want) {
				t.Errorf("%s's version stored the totals %+v; a measure of every block of its rendering sums to %+v", row.name, got, want)
			}
			if _, err := editCostApply(f.service, artifact.ID, []model.EditOp{{Op: "replace", Find: "Tail paragraph closes it.", With: "Tail paragraph ends it."}}, nil); err != nil {
				t.Fatalf("the first agent edit answered %v, want it taken", err)
			}
			work, held := readBlockWork(t, f.service)
			if !held {
				t.Fatal("this tree's document service records no block work")
			}
			for _, whole := range work.Whole {
				if whole.Cause == wholeCauseOwedIndex {
					t.Errorf("the first agent edit after %s counted the whole work %+v, an owed index", row.name, whole)
				}
			}
		})
	}
}

// A room whose load found the totals of its rendering stored keeps them through each browser
// commit's splice, so the agent edit that follows browser changes no version holds yet reads and
// renders only the block it edits and counts no whole path, and the version it writes stores the
// totals a measure of every block of its rendering sums to. The browser changes a list whose
// spread its tree does not hold, as the browser's editor writes one, whose record the room's
// splice takes from its bytes and the flag its render recorded.
func TestAnAgentEditAfterBrowserChangesMeasuresNoUntouchedBlock(t *testing.T) {
	t.Parallel()
	const markdown = "Intro paragraph names the work.\n\n- first item\n- second item\n\nMiddle paragraph holds.\n\nTail paragraph closes it.\n"
	database := storetest.Open(t)
	artifactID := createDocument(t, database, markdown)
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	var unheld func(*pmdoc.Node)
	unheld = func(node *pmdoc.Node) {
		node.ClearListSpread()
		for _, child := range node.Children {
			unheld(child)
		}
	}
	unheld(tree)
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewPgVersioned(database).AppendUpdate(context.Background(), artifactID, update); err != nil {
		t.Fatalf("store version 1's document: %v", err)
	}
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	reconcileBlockIndex(t, service, "")
	stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	readPointLoadRoom(t, service, artifactID)
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[1].Children[0].Children[0].Children[0].Text = "first item the browser rewrote"
		return tree
	})
	edited := editWorkBlockHolding(t, service, artifactID, "Tail paragraph closes it.")
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Tail paragraph closes it.", With: "Tail paragraph ends it."}}, nil); err != nil {
		t.Fatalf("the agent edit answered %v, want it taken", err)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's document service records no block work")
	}
	editWorkNoWhole(t, "the agent edit after browser changes no version holds", work)
	editWorkOnlyBlocks(t, "the edit reads", work.Read, edited)
	editWorkOnlyBlocks(t, "the edit renders", editWorkRenderedBlocks(work), edited)
	rendering, want := measuredTotalsOf(t, service, artifactID)
	if got, stored := storedTotals(t, service, artifactID, rendering); !stored || !reflect.DeepEqual(got, want) {
		t.Errorf("the edit after browser changes stored the totals %+v (%t); a measure of its rendering %q sums to %+v", got, stored, rendering, want)
	}
	if want.Spreading == 0 {
		t.Errorf("the measured totals %+v count no block holding an unheld spread: the browser's list does not test the room's splice", want)
	}
}

// The block-index reconciliation records the totals of the version it indexes, whoever wrote that
// version, under this build's rendering of the document's tree, in a room and with none: the next
// agent edit of that rendering takes them and measures no block it does not touch.
func TestTheBlockIndexPassRecordsTheTotalsOfTheVersionItIndexes(t *testing.T) {
	t.Parallel()
	for _, resident := range []bool{false, true} {
		t.Run(fmt.Sprintf("resident=%t", resident), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, versionTotalsMarkdown)
			tree, err := pmdoc.Parse(versionTotalsMarkdown)
			if err != nil {
				t.Fatal(err)
			}
			update, err := encodeDocumentTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := NewPgVersioned(database).AppendUpdate(context.Background(), artifactID, update); err != nil {
				t.Fatalf("store version 1's document: %v", err)
			}
			service := newTestServiceOn(t, database)
			service.settle = stagedAhead
			if resident {
				readPointLoadRoom(t, service, artifactID)
			}
			if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
				t.Fatalf("the block index indexed %d documents, want the seeded one (%+v)", tick.Documents, tick)
			}
			markdown, want := measuredTotalsOf(t, service, artifactID)
			got, stored := storedTotals(t, service, artifactID, markdown)
			if !stored || !reflect.DeepEqual(got, want) {
				t.Fatalf("after the block index of version 1 the stored totals of its rendering are %+v (%t); a measure of every block sums to %+v", got, stored, want)
			}
			// The seed's version carries no renderer stamp; the edit compares this build's.
			stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
			if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Tail paragraph closes it.", With: "Tail paragraph ends it."}}, nil); err != nil {
				t.Fatalf("the agent edit answered %v, want it taken", err)
			}
			if !resident {
				return
			}
			work, held := readBlockWork(t, service)
			if !held {
				t.Fatal("this tree's document service records no block work")
			}
			editWorkNoWhole(t, "the agent edit of the version the block index recorded the totals of", work)
		})
	}
}

// A document whose versions were all written before the totals were kept, and which owes no block
// index, has the totals of its latest version recorded by the block-index reconciliation of a
// process that keeps them (backfillVersionTotals), under this build's rendering of its tree, so its
// next agent edit owes nothing.
func TestTheBlockIndexBackfillsTheTotalsOfAVersionWrittenBeforeThem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, versionTotalsMarkdown)
	tree, err := pmdoc.Parse(versionTotalsMarkdown)
	if err != nil {
		t.Fatal(err)
	}
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewPgVersioned(database).AppendUpdate(context.Background(), artifactID, update); err != nil {
		t.Fatalf("store version 1's document: %v", err)
	}
	indexer := newTestServiceOn(t, database)
	indexer.settle = stagedAhead
	reconcileBlockIndex(t, indexer, "")
	// The version as a build that kept no totals left it: indexed, owing nothing, and no totals.
	if _, err := database.Pool.Exec(context.Background(), `delete from document_version_totals where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("clear the stored totals of document %s: %v", artifactID, err)
	}
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	tick := reconcileBlockIndex(t, service, "")
	if tick.Documents != 0 || tick.Totals != 1 {
		t.Fatalf("the reconciliation indexed %d owed documents and measured the totals of %d, want none owed and the one document's totals (%+v)", tick.Documents, tick.Totals, tick)
	}
	markdown, want := measuredTotalsOf(t, service, artifactID)
	if got, stored := storedTotals(t, service, artifactID, markdown); !stored || !reflect.DeepEqual(got, want) {
		t.Fatalf("after the backfill the stored totals of the version's rendering are %+v (%t); a measure of every block sums to %+v", got, stored, want)
	}
	if again := reconcileBlockIndex(t, service, ""); again.Totals != 0 {
		t.Errorf("the next tick measured the totals of %d documents, want none once every one holds them", again.Totals)
	}
}

// A totals backfill that finished under the served schema stays finished across an install of
// that same schema: the next reconciliation measures no document again, though one has lost its
// totals since, as a document the backfill could not measure stands.
//
//nolint:paralleltest // It installs a block schema for the whole process.
func TestAnInstallOfTheServedSchemaKeepsTheTotalsBackfillFinished(t *testing.T) {
	pmdoctest.UseBlockSchema(t, servedBlockSchema(t))
	database := storetest.Open(t)
	artifactID := createDocument(t, database, versionTotalsMarkdown)
	tree, err := pmdoc.Parse(versionTotalsMarkdown)
	if err != nil {
		t.Fatal(err)
	}
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewPgVersioned(database).AppendUpdate(context.Background(), artifactID, update); err != nil {
		t.Fatalf("store version 1's document: %v", err)
	}
	indexer := newTestServiceOn(t, database)
	indexer.settle = stagedAhead
	reconcileBlockIndex(t, indexer, "")
	clearTotals := func() {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `delete from document_version_totals where artifact_id = $1`, artifactID); err != nil {
			t.Fatalf("clear the stored totals of document %s: %v", artifactID, err)
		}
	}
	clearTotals()
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	if tick := reconcileBlockIndex(t, service, ""); tick.Totals != 1 {
		t.Fatalf("the backfill measured the totals of %d documents, want the one document's (%+v)", tick.Totals, tick)
	}
	clearTotals()
	if again := reconcileBlockIndex(t, service, ""); again.Totals != 0 {
		t.Fatalf("the next tick measured the totals of %d documents, want none once the backfill finished", again.Totals)
	}
	if hook := installAsTheInstaller(t, service, servedBlockSchema(t)); hook != nil {
		t.Fatal("the install of the served schema changed its JSON")
	}
	if after := reconcileBlockIndex(t, service, ""); after.Totals != 0 {
		t.Errorf("after an install of the served schema the tick measured the totals of %d documents, want none: the backfill had finished under that schema", after.Totals)
	}
}

// An operation that measured the owed index of the rendering it read, then panicked after its
// change with nothing recorded, leaves its write owing no block index: the write reads the
// document afresh, and where a version stored the totals of the rendering it reads then, the
// write's version is indexed in its own request, as the version of such a rendering is, and not
// left to the block-index reconciliation as an owed index of more blocks than a write indexes.
func TestAnAbandonedOperationLeavesItsWriteOwingNoIndex(t *testing.T) {
	t.Parallel()
	service, artifactID := versionTotalsRoom(t)
	markdown, totals := measuredTotalsOf(t, service, artifactID)
	if err := deleteTreeTotals(t, service.store.Pool, artifactID); err != nil {
		t.Fatalf("clear the stored totals of document %s: %v", artifactID, err)
	}
	service.blockIndexBound = 1
	if err := joinedWrite(service, func(ctx context.Context) error {
		service.SetAfterSpeculativeMutationForTest(func() { panic("the operation panics after its owed measure") })
		_, panicked := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Intro paragraph names", With: "Intro paragraph states"}}, editCostActor, nil)
		service.SetAfterSpeculativeMutationForTest(nil)
		if panicked == nil || !strings.Contains(panicked.Error(), "document mutation panicked") {
			return fmt.Errorf("the first operation answered %v, want its panic", panicked)
		}
		tx, _ := txFromContext(ctx)
		storeTotalsRow(t, tx, artifactID, markdown, totals)
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Tail paragraph closes it.", With: "Tail paragraph ends it."}}, editCostActor, nil); err != nil {
			return fmt.Errorf("the second operation: %w", err)
		}
		_, err := service.SnapshotVersion(ctx, artifactID, editCostActor)
		return err
	}); err != nil {
		t.Fatalf("the write whose first operation panicked: %v", err)
	}
	if versionTotalsIndexOwed(t, service, artifactID) {
		t.Error("the write's version left its block index owed: the abandoned operation's owed measure outlived it")
	}
}

// The block-index reconciliation that pays the index an agent edit left owed - an edit of a
// rendering no version stored totals of, past the blocks a write indexes in its own request -
// measures none of the totals that edit's version stored: it counts no whole render at
// versionTotalsWholeSite, from a resident room and from the store, and the totals of the version's
// rendering stay the ones the edit stored. A version whose totals no row holds is measured there
// once, and its totals are stored.
func TestTheOwedIndexPassMeasuresNoTotalsTheEditStored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		resident, dropped bool
	}{
		{"from the store", false, false},
		{"from a resident room", true, false},
		{"from the store, the version's totals dropped", false, true},
		{"from a resident room, the version's totals dropped", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := versionTotalsRoom(t)
			if err := deleteTreeTotals(t, service.store.Pool, artifactID); err != nil {
				t.Fatalf("clear the stored totals of document %s: %v", artifactID, err)
			}
			service.blockIndexBound = 1
			if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Intro paragraph names", With: "Intro paragraph states"}}, nil); err != nil {
				t.Fatalf("the edit answered %v, want it taken", err)
			}
			if !versionTotalsIndexOwed(t, service, artifactID) {
				t.Fatal("the edit paid its owed block index in its own request, want it left to the reconciliation")
			}
			markdown, want := measuredTotalsOf(t, service, artifactID)
			if row.dropped {
				if err := deleteTreeTotals(t, service.store.Pool, artifactID); err != nil {
					t.Fatalf("clear the stored totals of document %s: %v", artifactID, err)
				}
			} else if _, stored := storedTotals(t, service, artifactID, markdown); !stored {
				t.Fatalf("the edit's version stored no totals of its rendering %q", markdown)
			}
			if row.resident {
				readPointLoadRoom(t, service, artifactID)
			} else {
				closeDocumentRoom(t, service, artifactID)
			}
			service.startBlockWork()
			if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
				t.Fatalf("the reconciliation indexed %d documents, want the edited one (%+v)", tick.Documents, tick)
			}
			if versionTotalsIndexOwed(t, service, artifactID) {
				t.Fatal("the block index is still owed after the reconciliation")
			}
			work, held := readBlockWork(t, service)
			if !held {
				t.Fatal("this tree's document service records no block work")
			}
			measures := 0
			for _, whole := range work.Whole {
				if whole.Site == versionTotalsWholeSite {
					measures++
				}
			}
			wantMeasures := 0
			if row.dropped {
				wantMeasures = 1
			}
			if measures != wantMeasures {
				t.Errorf("the reconciliation measured the version's totals %d times (%+v), want %d", measures, work.Whole, wantMeasures)
			}
			if got, stored := storedTotals(t, service, artifactID, markdown); !stored || !reflect.DeepEqual(got, want) {
				t.Errorf("after the reconciliation the stored totals are %+v (%t); a measure of the version's rendering sums to %+v", got, stored, want)
			}
		})
	}
}

func versionTotalsIndexOwed(t *testing.T, service *Service, artifactID string) bool {
	t.Helper()
	var owed bool
	if err := service.store.Pool.QueryRow(context.Background(), `
		select version is null or store_owed_at is not null
		from document_block_versions where artifact_id = $1
	`, artifactID).Scan(&owed); err != nil {
		t.Fatalf("read whether the block index of %s is owed: %v", artifactID, err)
	}
	return owed
}

//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type versionTargetReads struct {
	pgx.Tx
	reads int
}

func (q *versionTargetReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "select to_kind, to_id from refs where from_kind = $1 and from_id = $2") {
		q.reads++
	}
	return q.Tx.Query(ctx, sql, args...)
}

func TestAVersionIndexReusesTheTargetsItsMentionPlanRead(t *testing.T) {
	t.Parallel()
	fixture := newVersionIndexFixture(t, 4<<10)
	rendered := versionIndexRendering(t, fixture.rendered.markdown+"\nSee dispatch://DOC-1.\n")
	if _, err := fixture.database.Pool.Exec(t.Context(), `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 2`, fixture.artifactID, rendered.markdown); err != nil {
		t.Fatal(err)
	}
	tx, err := fixture.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	counted := &versionTargetReads{Tx: tx}
	queued, ledger := queueWrites(t.Context(), counted)
	if _, _, err := fixture.service.indexDocument(queued, counted, fixture.artifactID, 2, fixture.versionAt, rendered.markdown, rendered, nil, false); err != nil {
		t.Fatal(err)
	}
	if counted.reads != 1 {
		t.Fatalf("version index read its held targets %d times, want once", counted.reads)
	}
	if err := ledger.writes.Send(queued); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(t.Context(), `select to_kind || ':' || to_id from refs where from_kind = 'artifact' and from_id = $1 order by to_kind, to_id`, fixture.artifactID)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(found, []string{"issue:DOC-1"}) {
		t.Fatalf("indexed targets = %v, want issue:DOC-1", found)
	}
}

func TestAVersionIndexFindsANewIssueInAnUntouchedUnlinkedBlock(t *testing.T) {
	t.Parallel()
	f := newSparseIndexFixture(t, func(string) string {
		return "Lead paragraph.\n\nTarget paragraph.\n\nUnchanged awaits DOC-120.\n\nTail paragraph.\n"
	})
	collect := func(stage, sql string, args ...any) []string {
		t.Helper()
		rows, err := f.service.store.Pool.Query(t.Context(), sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		return found
	}
	const documentRefs = `select to_kind || ':' || to_id from refs where from_kind = 'artifact' and from_id = $1 order by 1`
	const blockLinks = `select block_id || ' ' || kind || ' ' || to_kind || ':' || to_id from block_refs where artifact_id = $1 order by 1`
	if held, links := collect("read the document's references", documentRefs, f.id), collect("read the document's block links", blockLinks, f.id); len(held) != 0 || len(links) != 0 {
		t.Fatalf("before DOC-120 exists the document holds references %q and block links %q, want none", held, links)
	}
	if _, err := f.service.store.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('DOC-120', 'DOC', 120, 'Created later', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("create DOC-120: %v", err)
	}
	_, indexed := f.edit(t, false)
	if derived, whole := f.reads.derived.Load(), f.reads.whole.Load(); derived != 1 || whole != 0 {
		t.Fatalf("the edit's index streamed the stored blocks %d times and read them whole %d times, want one derived stream", derived, whole)
	}
	if indexed.tree != nil || indexed.document == nil {
		t.Fatalf("the edit indexed tree %t, document %t; want the room's sparse rendering", indexed.tree != nil, indexed.document != nil)
	}
	var mention []string
	for _, block := range indexed.offsets {
		if strings.Contains(indexed.markdown[block.From:block.To], "DOC-120") {
			mention = append(mention, block.ID)
		}
	}
	if len(mention) != 1 {
		t.Fatalf("the indexed rendering holds DOC-120 in blocks %q, want one", mention)
	}
	var changed int
	if err := f.service.store.Pool.QueryRow(t.Context(), `select changed_version from document_blocks where artifact_id = $1 and block_id = $2`, f.id, mention[0]).Scan(&changed); err != nil {
		t.Fatalf("read the row of block %s: %v", mention[0], err)
	}
	held, links := collect("read the document's references", documentRefs, f.id), collect("read the document's block links", blockLinks, f.id)
	if !slices.Equal(held, []string{"issue:DOC-120"}) || !slices.Equal(links, []string{mention[0] + " mentions issue:DOC-120"}) || changed != 2 {
		t.Fatalf("new issue in untouched block %s: document refs %q, block links %q, changed at %d; want [issue:DOC-120], [%s mentions issue:DOC-120], 2",
			mention[0], held, links, changed, mention[0])
	}
}

type versionIndexReads struct {
	artifact string
	armed    atomic.Bool
	derived  atomic.Int64
	whole    atomic.Int64
}

func (r *versionIndexReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !r.armed.Load() || len(data.Args) == 0 || fmt.Sprint(data.Args[0]) != r.artifact {
		return ctx
	}
	switch {
	case strings.Contains(data.SQL, "b.text_sha256 || case when b.node_kind is not null"):
		r.derived.Add(1)
	case strings.Contains(data.SQL, "b.changed_version, v.renderer_version") && !strings.Contains(data.SQL, "b.block_id = any($2::text[])"):
		r.whole.Add(1)
	}
	return ctx
}

func (r *versionIndexReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type sparseIndexFixture struct {
	service *Service
	reads   *versionIndexReads
	id      string
	refKey  string
}

type sparseIndexState struct {
	held  indexHeld
	graph []string
}

func sparseTypedMarkdown(document string) string {
	return "Lead paragraph.\n\nTarget paragraph.\n\n:::requirement{#goal}\nThe goal.\n:::\n\n" +
		"::::decision{#d1}\nWe ship on Friday.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::\n\n" +
		":::plan_task{#task serves=\"" + document + "#b-goal\"}\nServe the goal.\n:::\n\nTail paragraph.\n"
}

func newSparseIndexFixture(t *testing.T, markdown func(document string) string) sparseIndexFixture {
	t.Helper()
	reads := &versionIndexReads{}
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) { config.ConnConfig.Tracer = reads })
	id := createDocument(t, database, "# First")
	if _, err := database.Pool.Exec(t.Context(), `update artifacts set slug = 'spec', is_primary = true where id = $1`, id); err != nil {
		t.Fatalf("make the document its issue's spec: %v", err)
	}
	var issue, refKey string
	if err := database.Pool.QueryRow(t.Context(), `select issue_key, ref_key from artifacts where id = $1`, id).Scan(&issue, &refKey); err != nil {
		t.Fatalf("read the document's address: %v", err)
	}
	reads.artifact = id
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, id, markdown("dispatch://"+issue+"/spec"))
	actor := model.Actor{Kind: "user", ID: "alice"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		written, err := service.SnapshotVersion(ctx, id, actor)
		if err != nil {
			return err
		}
		return queueRequestVersionEvent(ctx, service, id, actor, written)
	}); err != nil {
		t.Fatalf("write version 2: %v", err)
	}
	reconcileBlockIndex(t, service, "")
	if err := service.warmLiveDocument(t.Context(), id); err != nil {
		t.Fatalf("warm the document's room: %v", err)
	}
	return sparseIndexFixture{service: service, reads: reads, id: id, refKey: refKey}
}

func (f sparseIndexFixture) edit(t *testing.T, deferBlocks bool) (held *pmdoc.Layout, indexed renderedTree) {
	t.Helper()
	actor := model.Actor{Kind: "user", ID: "alice"}
	f.service.startBlockWork()
	f.reads.armed.Store(true)
	defer f.reads.armed.Store(false)
	if err := joinedWrite(f.service, func(ctx context.Context) error {
		if _, err := f.service.ApplyOps(ctx, f.id, []model.EditOp{{Op: "replace", Find: "Target paragraph.", With: "Target changed."}}, actor, nil); err != nil {
			return err
		}
		if write := joinedLiveWrite(ctx, f.id); write != nil && write.pointRendering != nil {
			held = write.pointRendering.layout
		}
		rendered, _, err := f.service.captureLiveTextAndAuthors(ctx, f.id, nil)
		if err != nil {
			return err
		}
		tx, _ := txFromContext(ctx)
		staged, err := f.service.stageVersion(ctx, f.id, rendered, nil)
		if err != nil {
			return err
		}
		written, err := f.service.writeVersionTx(ctx, tx, f.id, rendered, actor, &versionWrite{staged: &staged, authors: []model.Actor{actor}, deferBlockIndex: deferBlocks})
		if err != nil {
			return err
		}
		indexed = staged.rendered
		return queueRequestVersionEvent(ctx, f.service, f.id, actor, VersionResult{Version: written.version, Wrote: true, Changes: written.changes, Blocks: written.blocks})
	}); err != nil {
		t.Fatalf("write the edit's version: %v", err)
	}
	return held, indexed
}

func (f sparseIndexFixture) owe(t *testing.T) {
	t.Helper()
	if _, err := f.service.store.Pool.Exec(t.Context(), `update document_block_versions set version = null where artifact_id = $1`, f.id); err != nil {
		t.Fatalf("owe the document's block index: %v", err)
	}
}

func (f sparseIndexFixture) owedCauses(t *testing.T) int {
	t.Helper()
	var work blockWorkJSON
	if err := json.Unmarshal(f.service.BlockWorkForTest(), &work); err != nil {
		t.Fatal(err)
	}
	owed := 0
	for _, whole := range work.Whole {
		if whole.Cause == wholeCauseOwedIndex {
			owed++
		}
	}
	return owed
}

func (f sparseIndexFixture) state(t *testing.T) sparseIndexState {
	t.Helper()
	rows, err := f.service.store.Pool.Query(t.Context(), `
		select format('%s %s %s:%s', current.from_id, current.kind, current.to_kind, current.to_id)
		from (`+graphstore.CurrentTupleRead(`t.from_id, t.kind, t.to_kind, t.to_id`, `t.from_id, t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = '`+refs.BlockNodeKind+`' and starts_with(t.from_id, $1 || '#')`)+`) current
		where current.asserted
		union all
		select format('node %s %s %s', n.id, n.supertag, n.state) from graph_nodes n
		where n.kind = '`+refs.BlockNodeKind+`' and starts_with(n.id, $1 || '#')
		order by 1
	`, f.refKey)
	if err != nil {
		t.Fatalf("read the document's block graph: %v", err)
	}
	graph, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the document's block graph: %v", err)
	}
	return sparseIndexState{held: indexHeldOf(t, f.service.store, f.id), graph: graph}
}

func (f sparseIndexFixture) requireUntouchedTypedBlocks(t *testing.T, state sparseIndexState, stage string) {
	t.Helper()
	for _, want := range []string{
		"node " + f.refKey + "#d1 " + refs.DecisionSupertag + " " + graphstore.StateLive,
		"node " + f.refKey + "#r1 " + refs.ReadingSupertag + " " + graphstore.StateLive,
		f.refKey + "#r1 " + graphstore.TuplePartOf + " " + refs.BlockNodeKind + ":" + f.refKey + "#d1",
		f.refKey + "#task serves " + refs.BlockNodeKind + ":" + f.refKey + "#goal",
	} {
		if !slices.Contains(state.graph, want) {
			t.Errorf("%s: the block graph lacks %q: %q", stage, want, state.graph)
		}
	}
	var pointers int
	if err := f.service.store.Pool.QueryRow(t.Context(), `
		select count(*) from block_refs
		where artifact_id = $1 and block_id = 'task' and kind = 'serves' and to_kind = $2 and to_id = $3
	`, f.id, refs.BlockNodeKind, f.refKey+"#goal").Scan(&pointers); err != nil {
		t.Fatalf("%s: read task's pointer row: %v", stage, err)
	}
	if pointers != 1 {
		t.Errorf("%s: the block index holds %d serves rows from task to goal, want 1", stage, pointers)
	}
}

func (f sparseIndexFixture) requireWholeIndexAsBefore(t *testing.T, before sparseIndexState, whose string) {
	t.Helper()
	f.owe(t)
	reconcileBlockIndex(t, f.service, "")
	assertIndexHeldAsBefore(t, f.service.store, f.id, before.held, "the whole reconciliation", whose)
	if after := f.state(t); !slices.Equal(after.graph, before.graph) {
		t.Errorf("the whole reconciliation changed %s block graph from %q to %q", whose, before.graph, after.graph)
	}
}

func sourceServes(t *testing.T, layout *pmdoc.Layout, stage string) []string {
	t.Helper()
	attrs, ok := layout.TypedAttributesTree()
	if !ok {
		t.Fatalf("%s: the layout holds no complete source attributes", stage)
	}
	for _, node := range attrs.Children {
		if node.ID() == "task" {
			if serves, _ := node.Attrs.Block["serves"].([]string); len(serves) == 1 {
				return serves
			}
			t.Fatalf("%s: task's source serves = %#v, want one block reference", stage, node.Attrs.Block["serves"])
		}
	}
	t.Fatalf("%s: the source attributes hold no task", stage)
	return nil
}

func TestASparseEditsDerivedIndexKeepsItsUnreadTypedBlocks(t *testing.T) {
	t.Parallel()
	f := newSparseIndexFixture(t, sparseTypedMarkdown)
	before := f.state(t)
	f.requireUntouchedTypedBlocks(t, before, "before the edit")
	held, indexed := f.edit(t, false)
	if derived, whole := f.reads.derived.Load(), f.reads.whole.Load(); derived != 1 || whole != 0 {
		t.Fatalf("the edit's index streamed the stored blocks %d times and read them whole %d times, want one derived stream", derived, whole)
	}
	var work blockWorkJSON
	if err := json.Unmarshal(f.service.BlockWorkForTest(), &work); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"goal", "d1", "task"} {
		if work.Read[id] != 0 {
			t.Errorf("the edit decoded untouched block %s %d times: %+v", id, work.Read[id], work.Read)
		}
	}
	for _, whole := range work.Whole {
		if whole.Cause == wholeCauseOwedIndex || whole.Site == indexWholeSite {
			t.Errorf("the edit's index took a whole path: %+v", work.Whole)
		}
		switch whole.Site {
		case "ReadInTransaction", "ReadUnshared", "batch rendering", "writtenRendering":
			t.Errorf("the edit read or rendered the document whole: %+v", work.Whole)
		}
	}
	if held == nil || indexed.tree != nil || indexed.document == nil || indexed.layout == nil {
		t.Fatalf("the edit indexed tree %t, document %t, layout %t from held layout %t; want a sparse rendering spliced into the room's",
			indexed.tree != nil, indexed.document != nil, indexed.layout != nil, held != nil)
	}
	if heldServes, indexedServes := sourceServes(t, held, "the room's rendering"), sourceServes(t, indexed.layout, "the indexed rendering"); &heldServes[0] != &indexedServes[0] {
		t.Error("the indexed rendering copied the untouched task's block[] value instead of borrowing the room's")
	}
	_, pointers, err := versionIndexSources(f.service.logger, f.id, indexed.markdown, indexed)
	if err != nil || !slices.ContainsFunc(pointers, func(pointer refs.Pointer) bool {
		return pointer.Block == "task" && pointer.Kind == "serves" && pointer.Target.Block == "goal"
	}) {
		t.Fatalf("the indexed rendering's pointers = %+v, %v; want task's serves of goal", pointers, err)
	}
	paid := f.state(t)
	if paid.held.at == nil || *paid.held.at != 3 {
		t.Fatalf("the edit indexed version %v, want 3", derefOrNil(paid.held.at))
	}
	f.requireUntouchedTypedBlocks(t, paid, "after the edit")
	f.requireWholeIndexAsBefore(t, paid, "the derived index's")
}

func TestAnOwedOrDeferredSparseEditKeepsTheWholeIndex(t *testing.T) {
	t.Parallel()
	three := 3
	for _, row := range []struct {
		name           string
		owed, deferred bool
		causes         int
		at             *int
	}{
		{name: "owed and paid inline", owed: true, causes: 1, at: &three},
		{name: "owed and deferred", owed: true, deferred: true, causes: 1},
		{name: "deferred past the block bound", deferred: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newSparseIndexFixture(t, sparseTypedMarkdown)
			if row.deferred {
				f.service.blockIndexBound = 1
			}
			if row.owed {
				f.owe(t)
			}
			f.edit(t, row.deferred)
			if derived, whole := f.reads.derived.Load(), f.reads.whole.Load(); derived != 0 || whole != 1 {
				t.Fatalf("the edit's index streamed the stored blocks %d times and read them whole %d times, want the whole index alone", derived, whole)
			}
			if causes := f.owedCauses(t); causes != row.causes {
				t.Fatalf("the edit recorded %d owed-index paths, want %d", causes, row.causes)
			}
			if at := blockIndexAt(t, f.service.store, f.id); !slices.Equal(optionalInts(at), optionalInts(row.at)) {
				t.Fatalf("the edit left the block index at %v, want %v", derefOrNil(at), derefOrNil(row.at))
			}
			reconcileBlockIndex(t, f.service, "")
			paid := f.state(t)
			if paid.held.at == nil || *paid.held.at != 3 {
				t.Fatalf("the index stands at %v after the reconciliation, want 3", derefOrNil(paid.held.at))
			}
			f.requireUntouchedTypedBlocks(t, paid, "after the edit")
			f.requireWholeIndexAsBefore(t, paid, "the edit's")
		})
	}
}

func optionalInts(value *int) []int {
	if value == nil {
		return nil
	}
	return []int{*value}
}

// An install that overtakes the edit's operation renders the edited document whole under the
// served schema; its version's derived index must still equal the whole index.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestASparseEditAnInstallOvertakesIndexesItsVersionAsTheWholeIndex(t *testing.T) {
	useCalloutKindUncreatable(t)
	f := newSparseIndexFixture(t, func(document string) string { return calloutsDocument + "\n" + sparseTypedMarkdown(document) })
	installAtFirstWriteCheck(t, f.service)
	f.edit(t, false)
	if stored := latestVersionMarkdown(t, f.service, f.id); strings.Count(stored, calloutKindDefault) != 2 || !strings.Contains(stored, "Target changed.") {
		t.Fatalf("the edit stored %q, want the edit with both callouts in the installed schema's spelling", stored)
	}
	if derived, whole := f.reads.derived.Load(), f.reads.whole.Load(); derived != 1 || whole != 0 {
		t.Fatalf("the edit's index streamed the stored blocks %d times and read them whole %d times, want one derived stream", derived, whole)
	}
	if causes := f.owedCauses(t); causes != 0 {
		t.Fatalf("the edit recorded %d owed-index paths, want none", causes)
	}
	paid := f.state(t)
	if paid.held.at == nil || *paid.held.at != 3 {
		t.Fatalf("the edit indexed version %v, want 3", derefOrNil(paid.held.at))
	}
	f.requireUntouchedTypedBlocks(t, paid, "after the edit")
	f.requireWholeIndexAsBefore(t, paid, "the derived index's")
}

package docs

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const backfilledDocuments = 25

func nestedSpec(slug string) string {
	return ":::::callout{#outer kind=\"note\" title=\"\"}\nOuter of " + slug + ".\n\n" +
		"::::callout{#middle kind=\"note\" title=\"\"}\nMiddle of " + slug + ".\n\n" +
		":::callout{#inner kind=\"note\" title=\"\"}\nInner of " + slug + ", after dispatch://CORE-2.\n:::\n\n::::\n\n:::::\n\n" +
		"Tail of " + slug + ".\n"
}

type blockState struct {
	nodeKind, nodeAddress string
	parent                string
	hasParent             bool
	changedVersion        int
	changedAt             time.Time
}

// If this test fails because it is brittle, delete it.
func TestTheBlockParentCensusReachesZeroAfterTheBackfill(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()

	documents := make([]string, 0, backfilledDocuments)
	for index := range backfilledDocuments {
		slug := fmt.Sprintf("spec%02d", index)
		id := createOwedDocument(t, database, service, "CORE-1", "", slug, nestedSpec(slug), "")
		settle(t, database, id)
		documents = append(documents, id)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body) values
			('CORE-1', '{"kind":"user","id":"Alice"}', 'A remark written before the store existed.'),
			('CORE-1', '{"kind":"session","id":"block-parent-census-session"}', 'A session''s remark written before the store existed.');
		update issues set route = 'role:block-parent-census-role' where key = 'CORE-1';
	`); err != nil {
		t.Fatalf("seed the comments and the route: %v", err)
	}
	ticks := drainBlockIndex(t, service, "seed")
	t.Logf("the seed's own indexing took %d tick(s)", ticks)
	before := blockStates(t, database)
	if len(before) == 0 {
		t.Fatal("the seed indexed no block, so this test would prove nothing")
	}
	nested := 0
	for _, state := range before {
		if state.hasParent {
			nested++
		}
	}
	if nested == 0 {
		t.Fatalf("the seed's own indexing gave none of its %d blocks a block parent, want the callouts nested inside each other", len(before))
	}
	takeTheStoreOff(t, database)
	for address, state := range blockStates(t, database) {
		if state.nodeKind != "" || state.hasParent {
			t.Fatalf("block %s still names node %q and parent %q after the store was taken off",
				address, state.nodeKind, state.parent)
		}
	}
	t.Logf("%d blocks, %d of them inside another block, over %d documents, written as a build before the store existed",
		len(before), nested, len(documents))

	report, err := graphcensus.Backfill(ctx, database, io.Discard)
	if err != nil {
		t.Fatalf("backfill the store: %v", err)
	}
	blocks := backfilledKind(t, report, refs.BlockNodeKind)
	if blocks.Rows != int64(len(before)) || blocks.Owed != int64(len(documents)) || !blocks.Complete {
		t.Fatalf("the backfill wrote %#v, want every one of the %d blocks, %d documents marked owed and the cutover complete",
			blocks, len(before), len(documents))
	}
	if blocks.Tuples != 4*blocks.Rows {
		t.Errorf("the backfill reports %d tuples for %d blocks, want %d: one in_document and three base attributes a block",
			blocks.Tuples, blocks.Rows, 4*blocks.Rows)
	}
	requireOneInDocumentPerBlock(t, database)

	afterBackfill := blockStates(t, database)
	for address, state := range afterBackfill {
		if state.hasParent {
			t.Errorf("block %s has parent %q right after the backfill; the backfill writes no parent_block_id",
				address, state.parent)
		}
		if state.nodeKind != refs.BlockNodeKind || state.nodeAddress != address {
			t.Errorf("block %s names node (%q, %q), want its own address under kind %s",
				address, state.nodeKind, state.nodeAddress, refs.BlockNodeKind)
		}
	}
	gate := takeStoreCensus(t, database)
	gateBlocks := censusOfBlocks(t, gate)
	if !gate.Refused() || gateBlocks.RowDifferences != int64(len(before)) {
		t.Fatalf("the census right after the backfill refused=%t with %d block difference(s), want a refusal naming all %d blocks",
			gate.Refused(), gateBlocks.RowDifferences, len(before))
	}
	t.Logf("the census right after the backfill refuses: %d block difference(s), the first being %q at %s",
		gateBlocks.RowDifferences, gateBlocks.ReportedRows[0].Cause, gateBlocks.ReportedRows[0].At)

	owedTicks := drainBlockIndex(t, service, "the backfill's mark")
	var owed int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from document_block_versions where version is null`).Scan(&owed); err != nil {
		t.Fatalf("count the documents still owed a block index: %v", err)
	}
	if owed != 0 {
		t.Fatalf("%d document(s) still owe a block index after %d tick(s)", owed, owedTicks)
	}

	after := blockStates(t, database)
	if len(after) != len(before) {
		t.Fatalf("the pass left %d blocks, want the %d it started with", len(after), len(before))
	}
	parents := currentBlockRelations(t, database, graphstore.TuplePartOf)
	for address, state := range after {
		parent, stated := blockParent(t, address, parents[address])
		if !stated {
			t.Errorf("block %s states no parent after the pass", address)
			continue
		}
		if state.hasParent != (parent != "") || state.parent != parent {
			t.Errorf("block %s projects parent %q (set %t), want the %q its part_of tuple names",
				address, state.parent, state.hasParent, parent)
		}
		if was := before[address]; state.hasParent != was.hasParent || state.parent != was.parent {
			t.Errorf("block %s has parent %q (set %t) after the pass, want the %q (set %t) the seed's own indexing gave it",
				address, state.parent, state.hasParent, was.parent, was.hasParent)
		}
	}

	passed := takeStoreCensus(t, database)
	for _, kind := range passed.Kinds {
		for _, difference := range append(append([]graphcensus.Difference{},
			kind.ReportedRows...), kind.ReportedNodes...) {
			t.Errorf("the census reads a difference of kind %s at %s: %s",
				kind.Kind, difference.At, difference.Cause)
		}
		t.Logf("census kind=%s rows=%d nodes=%d row differences=%d node differences=%d",
			kind.Kind, kind.Rows, kind.Nodes, kind.RowDifferences, kind.NodeDifferences)
	}
	if passed.Differences() != 0 || passed.Rows() == 0 || passed.Refused() {
		t.Fatalf("the census read %d difference(s) over %d row(s) and refused=%t, want it to pass",
			passed.Differences(), passed.Rows(), passed.Refused())
	}

	for address, state := range after {
		was := before[address]
		if state.changedVersion != was.changedVersion || !state.changedAt.Equal(was.changedAt) {
			t.Errorf("block %s changed at version %d, %s; it was version %d, %s before the pass, and nothing edited it",
				address, state.changedVersion, state.changedAt, was.changedVersion, was.changedAt)
		}
	}

	rows, bytes := tableSize(t, database, "document_blocks")
	t.Logf("document_blocks holds %d rows at pg_total_relation_size %d bytes", rows, bytes)
}

func drainBlockIndex(t *testing.T, service *Service, what string) int {
	t.Helper()
	cursor := ""
	for ticks := 1; ticks <= 64; ticks++ {
		tick := reconcileBlockIndex(t, service, cursor)
		cursor = tick.Cursor.Documents
		t.Logf("%s: tick %d indexed %d document(s), %d owed after it", what, ticks, tick.Documents, tick.OwedDocuments)
		if tick.Documents == 0 && tick.OwedDocuments == 0 {
			return ticks
		}
	}
	t.Fatalf("%s: the block index still owes documents after 64 ticks", what)
	return 0
}

func takeTheStoreOff(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`delete from graph_tuples where from_kind = 'block'`,
		`delete from graph_tuples where to_kind = 'block'`,
		`update document_blocks set node_kind = null, node_address = null, parent_block_id = null`,
		`update block_refs set node_kind = null, node_address = null`,
		`delete from graph_nodes where kind = 'block'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("take the store off the seeded rows (%s): %v", statement, err)
		}
	}
}

func blockStates(t *testing.T, database *store.Store) map[string]blockState {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select node_id, coalesce(node_kind, ''), coalesce(node_address, ''),
		       parent_block_id, changed_version, changed_at
		from document_blocks
	`)
	if err != nil {
		t.Fatalf("read the blocks: %v", err)
	}
	defer rows.Close()
	states := map[string]blockState{}
	for rows.Next() {
		var address string
		var state blockState
		var parent *string
		if err := rows.Scan(&address, &state.nodeKind, &state.nodeAddress, &parent,
			&state.changedVersion, &state.changedAt); err != nil {
			t.Fatalf("scan a block: %v", err)
		}
		if parent != nil {
			state.parent, state.hasParent = *parent, true
		}
		states[address] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the blocks: %v", err)
	}
	return states
}

func currentBlockParent(t *testing.T, database *store.Store, address string) (string, bool) {
	t.Helper()
	held, err := graphstore.CurrentOut(context.Background(), database.Pool,
		refs.BlockNodeKind, address, []string{graphstore.TuplePartOf})
	if err != nil {
		t.Fatalf("read the parent of %s: %v", address, err)
	}
	return blockParent(t, address, held)
}

func blockParent(t *testing.T, address string, held []graphstore.Tuple) (string, bool) {
	t.Helper()
	if len(held) != 1 {
		if len(held) > 1 {
			t.Errorf("block %s is part of %d things at once: %#v", address, len(held), held)
		}
		return "", false
	}
	if held[0].ToKind != refs.BlockNodeKind {
		return "", true
	}
	for index := range held[0].ToID {
		if held[0].ToID[index] == '#' {
			return held[0].ToID[index+1:], true
		}
	}
	t.Fatalf("the parent of %s is block %q, which holds no block id", address, held[0].ToID)
	return "", false
}

func currentBlockRelations(t *testing.T, database *store.Store, kind string) map[string][]graphstore.Tuple {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select from_id, to_kind, to_id from (`+
		graphstore.CurrentTupleRead(`t.from_id, t.to_kind, t.to_id`, `t.from_id, t.to_kind, t.to_id, t.asserted`,
			`t.from_kind = $1 and t.kind = $2 and t.to_kind <> '`+graphstore.KindValue+`'`)+`
		) newest where asserted
	`, refs.BlockNodeKind, kind)
	if err != nil {
		t.Fatalf("read the blocks' %s tuples: %v", kind, err)
	}
	held := make(map[string][]graphstore.Tuple)
	var tuple graphstore.Tuple
	if _, err := pgx.ForEachRow(rows, []any{&tuple.FromID, &tuple.ToKind, &tuple.ToID}, func() error {
		held[tuple.FromID] = append(held[tuple.FromID], tuple)
		return nil
	}); err != nil {
		t.Fatalf("read the blocks' %s tuples: %v", kind, err)
	}
	return held
}

func requireOneInDocumentPerBlock(t *testing.T, database *store.Store) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select d.node_id, a.ref_key from document_blocks d join artifacts a on a.id = d.artifact_id
		order by d.node_id
	`)
	if err != nil {
		t.Fatalf("read the blocks and their documents: %v", err)
	}
	type member struct{ address, document string }
	members, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (member, error) {
		var held member
		err := row.Scan(&held.address, &held.document)
		return held, err
	})
	if err != nil {
		t.Fatalf("read the blocks and their documents: %v", err)
	}
	memberships := currentBlockRelations(t, database, refs.TupleInDocument)
	for _, block := range members {
		held := memberships[block.address]
		if len(held) != 1 || held[0].ToKind != "artifact" || held[0].ToID != block.document {
			t.Errorf("block %s is in %+v right after the backfill, want one in_document tuple to artifact/%s",
				block.address, held, block.document)
		}
	}
}

func takeStoreCensus(t *testing.T, database *store.Store) *graphcensus.StoreReport {
	t.Helper()
	report, err := graphcensus.StoreCensus(context.Background(), database.Pool.Config().ConnString(), false, ReturnDeclined)
	if err != nil {
		t.Fatalf("take the store census: %v", err)
	}
	return report
}

func censusOfBlocks(t *testing.T, report *graphcensus.StoreReport) graphcensus.KindReport {
	t.Helper()
	for _, kind := range report.Kinds {
		if kind.Kind == refs.BlockNodeKind {
			return kind
		}
	}
	t.Fatalf("the census holds no block kind: %#v", report.Kinds)
	return graphcensus.KindReport{}
}

func backfilledKind(t *testing.T, report graphcensus.BackfillReport, kind string) graphcensus.KindBackfill {
	t.Helper()
	for _, done := range report.Kinds {
		if done.Kind == kind {
			return done
		}
	}
	t.Fatalf("the backfill reports no kind %s: %#v", kind, report.Kinds)
	return graphcensus.KindBackfill{}
}

func tableSize(t *testing.T, database *store.Store, name string) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	var rows, bytes int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from `+name).Scan(&rows); err != nil {
		t.Fatalf("count the rows of %s: %v", name, err)
	}
	if err := database.Pool.QueryRow(ctx, `select pg_total_relation_size($1)`, name).Scan(&bytes); err != nil {
		t.Fatalf("read the size of %s: %v", name, err)
	}
	return rows, bytes
}

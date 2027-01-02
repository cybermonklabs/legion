package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	heldDocumentPlanBlocks = 1000
	heldDocumentPlanOthers = 400
)

// The read finds a document's blocks by the document's part of their addresses, through graph_nodes_block_owner_key.
// So it answers each block, also one that states no in_document, and none of a document whose address starts with
// this one's. One control starts from the in_document tuples and loses the blocks that state none. The other
// compares the address in the default collation, which no index keys.
func TestTheHeldDocumentReadProbesEachMembersNodeOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	const refKey, longerRefKey, cause = "PLAN-1/spec", "PLAN-1/spec-2", int64(9900001)
	at := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	nodes := make([]graphstore.Node, 0, heldDocumentPlanBlocks)
	tuples := make([]graphstore.Tuple, 0, 2*heldDocumentPlanBlocks)
	for index := range heldDocumentPlanBlocks + 2 {
		document := refKey
		if index >= heldDocumentPlanBlocks {
			document = longerRefKey
		}
		address := blockNodeAddress(document, fmt.Sprintf("b%05d", index))
		node := blockNode(address, IndexedVersion{RefKey: document, Writer: who}, at, graphstore.StateLive, graphstore.TypeBlock, false)
		node.SourceEvent = cause
		nodes = append(nodes, node)
		tuples = append(tuples, graphstore.Tuple{
			FromKind: BlockNodeKind, FromID: address, Kind: graphstore.LinkCopiedFrom, ToKind: graphstore.KindAsk, ToID: "77777777-7777-4777-8777-7777777777a1",
			At: at, Who: who, SourceEvent: cause, Asserted: true,
		})
		if index%2 == 0 {
			tuples = append(tuples, graphstore.Tuple{
				FromKind: BlockNodeKind, FromID: address, Kind: graphstore.LinkInDocument, ToKind: "artifact", ToID: document,
				At: at, Who: who, SourceEvent: cause, Asserted: true,
			})
		}
	}
	seed := explaintest.BatchedBy(t, func(tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueWrite(b, nodes, tuples)
			return nil
		})
	})
	keyed := map[string]string{"graph_nodes": "graph_nodes_block_owner_key", "graph_tuples": explaintest.AnyIndex}

	open := func(t *testing.T) (*store.Store, *explaintest.IndexKeys) {
		t.Helper()
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', 'PLAN-3/other-' || document || '#b' || block, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
			from generate_series(1, $1::int) document cross join generate_series(1, 5) block`, heldDocumentPlanOthers); err != nil {
			t.Fatalf("write the blocks of other documents: %v", err)
		}
		analyzeRelations(t, database, "graph_nodes", "graph_tuples")
		return database, explaintest.NewIndexKeys(database.Pool)
	}
	database, keys := open(t)
	read := heldDocumentStatement(t, ctx, database, seed, refKey)
	control := explaintest.Statement{SQL: explaintest.Spliced(t, read.SQL, heldDocumentInDefaultCollation), Args: read.Args}

	for index, mode := range explaintest.PlanCacheModes {
		t.Run("the read under "+mode, func(t *testing.T) {
			t.Parallel()
			database, keys := database, keys
			if index > 0 {
				database, keys = open(t)
			}
			const name = "the held document read"
			forbidden, allowed := explaintest.UnprobedReads(t, keys, explaintest.ExplainAfter(t, ctx, database.Pool, seed, read, mode, "json"), keyed)
			if len(forbidden) > 0 {
				t.Errorf("%s under %s reads its batch more than once or a table other than by its key:\n  %s\nplan:\n%s",
					name, mode, strings.Join(forbidden, "\n  "), explaintest.ExplainAfter(t, ctx, database.Pool, seed, read, mode, "text"))
				return
			}
			t.Logf("%s under %s probes each row of its batch once:\n  %s", name, mode, strings.Join(allowed, "\n  "))
		})
	}
	for _, mode := range explaintest.PlanCacheModes {
		t.Run("the control under "+mode, func(t *testing.T) {
			t.Parallel()
			database, keys := open(t)
			const name = "the held document read in the default collation"
			forbidden, _ := explaintest.UnprobedReads(t, keys, explaintest.ExplainAfter(t, ctx, database.Pool, seed, control, mode, "json"), keyed)
			if len(forbidden) == 0 {
				t.Errorf("%s, the control, passes the check under %s, so the check cannot tell a read of every block from this one:\n%s",
					name, mode, explaintest.ExplainAfter(t, ctx, database.Pool, seed, control, mode, "text"))
				return
			}
			t.Logf("%s under %s plans and fails the check, as the control must:\n  %s", name, mode, strings.Join(forbidden, "\n  "))
		})
	}
}

func heldDocumentStatement(t *testing.T, ctx context.Context, database *store.Store, seed []explaintest.Statement, refKey string) explaintest.Statement {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range seed {
		if _, err := tx.Exec(ctx, statement.SQL, statement.Args...); err != nil {
			t.Fatalf("seed the document's blocks: %v", err)
		}
	}
	recorded := &explaintest.RecordedTx{Tx: tx}
	held, err := heldDocumentBlocks(ctx, recorded, refKey)
	if err != nil {
		t.Fatalf("read what the store states of %s: %v", refKey, err)
	}
	if len(held) != heldDocumentPlanBlocks {
		t.Fatalf("the read answered %d blocks of %s, want the %d the seed wrote", len(held), refKey, heldDocumentPlanBlocks)
	}
	read := recorded.Holding(t, "split_part(n.id, '#', 1)")
	for _, answer := range []struct {
		name, sql string
		blocks    int
	}{
		{"the read", read.SQL, heldDocumentPlanBlocks},
		{"the control that starts from the in_document tuples", explaintest.Spliced(t, read.SQL, heldDocumentFromMemberships), heldDocumentPlanBlocks / 2},
	} {
		var blocks int
		if err := tx.QueryRow(ctx, `select count(distinct held.id) from (`+answer.sql+`) held (id)`, read.Args...).Scan(&blocks); err != nil {
			t.Fatalf("count the blocks that %s answers: %v", answer.name, err)
		}
		if blocks != answer.blocks {
			t.Errorf("%s answers %d blocks for %s, want %d", answer.name, blocks, refKey, answer.blocks)
		}
	}
	return read
}

var (
	heldDocumentFromMemberships = explaintest.Part{
		Name: "the start from the in_document tuples", Opens: "select substr(n.id, length($1) + 2) from graph_nodes n", Closes: "and n.state",
		Text: "select distinct n.id from graph_nodes n join graph_tuples t on t.from_kind = n.kind and t.from_id = n.id\n\t\t" +
			"where t.to_kind = 'artifact' and t.to_id = $1 and t.kind = '" + graphstore.TupleInDocument + "' and n.kind = '" + BlockNodeKind + "'\n\t\t  ",
	}
	heldDocumentInDefaultCollation = explaintest.Part{
		Name: "the owner's part of an address in the default collation", Opens: ` collate "C" = $1`, Closes: "\n", Text: " = $1",
	}
)

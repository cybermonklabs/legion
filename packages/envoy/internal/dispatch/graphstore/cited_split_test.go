package graphstore

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestACitedWriteAppendsEveryFactOnceAndMovesEveryNode (UncausedTuple.Cited): a held write whose
// cited tuples stand among its relations, after one it states as its own, appends each of its
// facts once under its cause - the cited ones in their own statement, the rest beside the base
// attributes of its nodes - and moves every node it wrote onto that cause with its base
// attributes. The cited tuples stand before the base slot, so the statement of the rest must start
// its nodes after the kept tuples alone: counted short, it bound a cited tuple among them, which
// the request role refuses when its far end is hidden, and moved only some of the nodes.
func TestACitedWriteAppendsEveryFactOnceAndMovesEveryNode(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	const cause = int64(9700001)
	const document = "CITED-1/spec"
	nodes := make([]Node, 2)
	for index := range nodes {
		nodes[index] = Node{
			Kind: "block", ID: fmt.Sprintf("%s#b%d", document, index), Supertag: "block",
			Visibility: VisibilityProject, State: StateLive, MadeAt: at, MadeBy: who, Restates: true,
		}
	}
	fact := func(kind, toKind, toID string) Tuple {
		return Tuple{FromKind: "block", FromID: nodes[0].ID, Kind: kind, ToKind: toKind, ToID: toID, At: at, Who: who, Asserted: true}
	}
	stated := []Tuple{
		fact("in_document", "artifact", document),
		fact("mentions", "issue", "CITED-11"),
		fact("mentions", "issue", "CITED-12"),
		fact("mentions", "issue", "CITED-13"),
		fact("title", KindValue, "first"),
	}
	held := PlanUncaused(nodes, stated)
	for index := 1; index <= 3; index++ {
		held.Tuples[index].Cited = true
	}
	runInOneTransaction(t, database, "the cited write", func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			QueueNodes(b, held)
			QueueCaused(b, held, cause)
			return nil
		})
	})
	for _, tuple := range stated {
		var appended int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5 and source_event = $6`,
			tuple.FromKind, tuple.FromID, tuple.Kind, tuple.ToKind, tuple.ToID, cause).Scan(&appended); err != nil {
			t.Fatalf("count the %s tuple to %s: %v", tuple.Kind, tuple.ToID, err)
		}
		if appended != 1 {
			t.Errorf("the %s tuple to %s:%s is appended %d times under the write's cause, want once", tuple.Kind, tuple.ToKind, tuple.ToID, appended)
		}
	}
	for _, node := range nodes {
		requireOneCause(t, database, node.Kind, node.ID, cause)
	}
}

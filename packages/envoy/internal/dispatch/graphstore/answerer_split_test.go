package graphstore

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAnAnswerersWriteAppendsEveryFactOnceAndMovesEveryNode (UncausedTuple.ToAnswerer): a held
// write holding facts to the person who answered, beside a node and a fact of its own, writes the
// answerer's node by a node write of its own and appends the facts to that person in statements of
// their own, as the owner, and the rest as before. Each fact is appended once under the write's
// cause, and each node, the answerer's and the other, is moved onto that cause with its base
// attributes: the answerer's node must ride the owner's statements, or its mark would be left on
// its row and its visibility and state stated by nothing.
func TestAnAnswerersWriteAppendsEveryFactOnceAndMovesEveryNode(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "vera"}
	const cause = int64(9700101)
	const ask = "00000000-0000-4000-8000-0000000a5001"
	nodes := []Node{
		{Kind: "block", ID: "ANSWER-1/spec#b0", Supertag: "block", Visibility: VisibilityProject, State: StateLive, MadeAt: at, MadeBy: who},
		PersonNode("vera", who, at, NoEvent),
	}
	fact := func(kind, toKind, toID string) Tuple {
		return Tuple{FromKind: KindAsk, FromID: ask, Kind: kind, ToKind: toKind, ToID: toID, At: at, Who: who, Asserted: true}
	}
	stated := []Tuple{
		fact(TupleAnswerState, KindValue, "answered"),
		fact(TupleAnsweredBy, KindPerson, "vera"),
		fact(TupleDecidedBy, KindPerson, "vera"),
	}
	held := PlanUncaused(nodes, stated)
	held.Tuples[1].ToAnswerer = true
	held.Tuples[2].ToAnswerer = true
	runInOneTransaction(t, database, "the answerer's write", func(ctx context.Context, tx pgx.Tx) error {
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

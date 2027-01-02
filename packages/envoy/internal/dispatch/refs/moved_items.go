package refs

import (
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var movedItemKinds = KindsOf(graphstore.KindAsk, graphstore.KindComment, graphstore.KindRequirement, graphstore.KindCheck)

// ItemMovedToSQL is the SQL of the canonical dispatch:// address of the item that the item of
// kind and id became by a change of its kind (graphstore.ItemMovedToSQL), where the reader whose
// credential is bound at param (VisibilityArg) may see that last item, and null otherwise, as for
// an item whose kind never changed. The last item is an ask, a comment, a requirement or a check,
// none of them a standing kind, so the test is its own kind's predicate over its row (VisibleEnd),
// with no test of staleness.
func ItemMovedToSQL(kind, id, param string) string {
	return graphstore.ItemMovedToSQL(kind, id, func(kindExpr, idExpr string) string {
		return VisibleEnd(movedItemKinds, kindExpr, idExpr, true, param)
	})
}

// QueueItemMovedTo queues the read of ItemMovedToSQL for who into address, "" where there is none.
func QueueItemMovedTo(b *store.ReadBatch, who model.Actor, kind, id string, address *string) {
	b.Queue(`select coalesce(`+ItemMovedToSQL("$1::text", "$2::text", "$3")+`, '')`, kind, id, VisibilityArg(who)).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(address); err != nil {
			return fmt.Errorf("follow the changes of %s %s: %w", kind, id, err)
		}
		return nil
	})
}

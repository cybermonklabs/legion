package refs

import (
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var movedItemKinds = KindsOf(graphstore.KindAsk, graphstore.KindComment, graphstore.KindRequirement, graphstore.KindCheck)

// ItemMovedToSQL is the SQL of the canonical dispatch:// address of the item that the item of
// kind and id became by a change of its kind (graphstore.ItemMovedToSQL), where the reader may see
// that last item, and null otherwise, as for an item whose kind never changed. The reader's
// credential is bound at param (VisibilityArg), and viewer binds the projects they see
// (readerArgument), nil for a reader who sees every row. The last item is an ask, a comment, a
// requirement or a check, none of them a standing kind, so the test is its own kind's predicate
// over its row (VisibleEnd), with no test of staleness, and the rule of its project: the rule an
// ask's or a comment's own loader holds its row to (itemAccess), and a requirement's or a check's
// node rule (access.StoreNodeClause), since each of those is in its issue's project.
func ItemMovedToSQL(kind, id, param string, viewer func() string) string {
	return graphstore.ItemMovedToSQL(kind, id, func(kindExpr, idExpr string) string {
		return VisibleEnd(movedItemKinds, kindExpr, idExpr, true, param) + movedItemReadable(kindExpr, idExpr, viewer)
	})
}

func movedItemReadable(kindExpr, idExpr string, viewer func() string) string {
	if viewer == nil {
		return ""
	}
	item := store.CastableUUID(idExpr)
	return ` and (case ` + kindExpr + `
		when '` + graphstore.KindAsk + `' then exists (select 1 from ` + store.RowByKey(`asks`, `moved_ask`, `id`, item) + ` where true` +
		itemAccess(ItemAsk, "moved_ask", viewer) + ` offset 0)
		when '` + graphstore.KindComment + `' then exists (select 1 from ` + store.RowByKey(`comments`, `moved_comment`, `id`, item) + ` where true` +
		itemAccess(ItemComment, "moved_comment", viewer) + ` offset 0)
		else exists (select 1 from graph_nodes moved_node where moved_node.kind = ` + kindExpr + ` and moved_node.id = ` + idExpr + `
			and ` + access.StoreNodeClause("moved_node", viewer()) + ` offset 0) end)`
}

// QueueItemMovedTo queues the read of ItemMovedToSQL for who into address, "" where there is none.
// It refuses an actor that carries no viewer (ErrNoViewer).
func QueueItemMovedTo(b *store.ReadBatch, who model.Actor, kind, id string, address *string) error {
	args := []any{kind, id, VisibilityArg(who)}
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		return err
	}
	read := `select coalesce(` + ItemMovedToSQL("$1::text", "$2::text", "$3", viewer) + `, '')`
	b.Queue(read, args...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(address); err != nil {
			return fmt.Errorf("follow the changes of %s %s: %w", kind, id, err)
		}
		return nil
	})
	return nil
}

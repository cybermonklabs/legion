package refs

import (
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var movedItemKinds = KindsOf(graphstore.KindAsk, graphstore.KindComment, graphstore.KindRequirement, graphstore.KindCheck)

// ItemMovedToSQL is the SQL of the canonical dispatch:// address of the item that the item of
// kind and id became by a change of its kind (graphstore.ItemMovedToSQL), where the reader may see
// that last item, and null otherwise, as for an item whose kind never changed. The reader may see
// it where its own kind's predicate over its row passes for the credential bound at param
// (VisibilityArg: VisibleEnd, with no test of staleness, since none of the four kinds is a
// standing kind), and where the reader may read it by the project rule that every read holds that
// kind to, for the viewer that viewer binds (readerArgument; nil for a reader who sees every row):
// an ask's and a comment's is the rule of their node kinds (itemAccess, over the moved item's row
// and not the row of the item that moved, so a loader reads no row of its own again), and a
// requirement's and a check's, nodes that the graph store holds alone, the store's
// (storeSourceReadable).
func ItemMovedToSQL(kind, id, param string, viewer func() string) string {
	return graphstore.ItemMovedToSQL(kind, id, func(kindExpr, idExpr string) string {
		visible := VisibleEnd(movedItemKinds, kindExpr, idExpr, true, param)
		if viewer == nil {
			return visible
		}
		return visible + ` and (case ` + kindExpr + `
			when '` + graphstore.KindAsk + `' then ` + movedItemReadable(ItemAsk, idExpr, viewer) + `
			when '` + graphstore.KindComment + `' then ` + movedItemReadable(ItemComment, idExpr, viewer) + `
			when '` + graphstore.KindRequirement + `' then ` + storeSourceReadable(graphstore.KindRequirement)(idExpr, true, viewer) + `
			when '` + graphstore.KindCheck + `' then ` + storeSourceReadable(graphstore.KindCheck)(idExpr, true, viewer) + `
			else false end)`
	})
}

func movedItemReadable(kind ItemKind, id string, viewer func() string) string {
	tables, _ := kind.tables()
	return `exists (select 1 from ` + tables.items + ` moved_item where moved_item.id = ` + store.CastableUUID(id) +
		itemAccess(kind, "moved_item", viewer) + ` offset 0)`
}

// ItemMovedToQueue queues the read of ItemMovedToSQL for one item into address, "" where there is
// none.
type ItemMovedToQueue func(b *store.ReadBatch, kind, id string, address *string)

// ItemMovedToRead is the read of ItemMovedToSQL for who, or ErrNoViewer for an actor that carries
// no viewer.
func ItemMovedToRead(who model.Actor) (ItemMovedToQueue, error) {
	args := []any{nil, nil, VisibilityArg(who)}
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		return nil, err
	}
	statement := `select coalesce(` + ItemMovedToSQL("$1::text", "$2::text", "$3", viewer) + `, '')`
	return func(b *store.ReadBatch, kind, id string, address *string) {
		bound := slices.Clone(args)
		bound[0], bound[1] = kind, id
		b.Queue(statement, bound...).QueryRow(func(row pgx.Row) error {
			if err := row.Scan(address); err != nil {
				return fmt.Errorf("follow the changes of %s %s: %w", kind, id, err)
			}
			return nil
		})
	}, nil
}

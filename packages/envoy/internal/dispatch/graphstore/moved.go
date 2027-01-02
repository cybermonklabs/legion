package graphstore

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const TupleMovedTo = "moved_to"

const MovedToHops = 8

type Moved struct {
	Address, Ask, Lens string
}

func MovedTo(ctx context.Context, q store.Queryer, address string) (Moved, bool, error) {
	if !strings.Contains(address, "#") {
		var lens *string
		if err := q.QueryRow(ctx, `select block_moved_to($1)`, address).Scan(&lens); err != nil {
			return Moved{}, false, fmt.Errorf("follow the moves of %s: %w", address, err)
		}
		if lens == nil {
			return Moved{}, false, nil
		}
		return Moved{Address: "dispatch://" + KindLens + "/" + *lens, Lens: *lens}, true, nil
	}
	var kind, id, issue, project, slug *string
	if err := q.QueryRow(ctx, `
		select reach.kind, reach.id, k.issue_key, a.project_key, a.slug
		from moved_to_reach($1) reach
		left join lateral (select k.issue_key, k.block_artifact_id from `+store.RowByKey("asks", "k", "id", `case when reach.kind = '`+KindAsk+`' then reach.id::uuid end`)+`) k on true
		left join artifacts a on a.id = k.block_artifact_id
	`, address).Scan(&kind, &id, &issue, &project, &slug); err != nil {
		return Moved{}, false, fmt.Errorf("follow the moves of %s: %w", address, err)
	}
	switch {
	case kind == nil || id == nil:
		return Moved{}, false, nil
	case *kind != KindAsk:
		return Moved{Address: *id}, true, nil
	case issue != nil:
		return Moved{Address: "dispatch://" + *issue + "/ask/" + *id, Ask: *id}, true, nil
	case project != nil && slug != nil && *project != "" && *slug != "":
		return Moved{Address: "dispatch://" + *project + "/artifact/" + *slug + "/ask/" + *id, Ask: *id}, true, nil
	}
	return Moved{Ask: *id}, true, nil
}

// ItemMovedToSQL is the SQL of the canonical dispatch:// address of the item that the item of
// kind and id became by a change of its kind, the last of a chain of such changes (item_moved_to),
// where visible, given that item's kind and id as SQL, is true of it, and null otherwise. visible is
// asked only of an item that changed kind, so a list of items that never changed reads nothing more.
func ItemMovedToSQL(kind, id string, visible func(kindExpr, idExpr string) string) string {
	return `(select case when moved.kind in ('` + KindRequirement + `', '` + KindCheck + `') then 'dispatch://' || moved.kind || '/' || moved.id
		else 'dispatch://' || coalesce(
			(select k.issue_key from asks k where moved.kind = '` + KindAsk + `' and k.id = ` + store.CastableUUID("moved.id") + `),
			(select c.issue_key from comments c where moved.kind = '` + KindComment + `' and c.id = ` + store.CastableUUID("moved.id") + `)
		) || '/' || moved.kind || '/' || moved.id end
		from public.item_moved_to(` + kind + `, ` + id + `) moved
		where moved.kind is not null and ` + visible("moved.kind", "moved.id") + `)`
}

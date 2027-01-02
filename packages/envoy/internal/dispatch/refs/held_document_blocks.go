package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type blockParentDifference struct {
	block   int
	retract []blockFarEnd
	holds   bool
}

func heldBlockParentDifferences(
	ctx context.Context,
	q store.Queryer,
	refKey string,
	blockIDs []string,
	parentIDs []*string,
	askIDs []*string,
) ([]blockParentDifference, error) {
	rows, err := q.Query(ctx, `
		select block.ordinality,
		       array_agg(current.to_kind) filter (where not current.wanted),
		       array_agg(current.to_id) filter (where not current.wanted),
		       coalesce(bool_or(current.wanted), false)
		from unnest($1::text[], $2::text[], $8::text[]) with ordinality as block (id, parent, ask)
		left join lateral (
			select held.to_kind, held.to_id,
			       held.to_kind = case when block.ask is not null then $9 when block.parent is null then $6 else $3 end
			       and held.to_id = case when block.ask is not null then block.ask
			                             when block.parent is null then $7 else $7 || '#' || block.parent end
			         as wanted
			from (
				`+graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = $3 and t.from_id = $7 || '#' || block.id and t.kind = $4
				  and t.to_kind <> $5`)+`
			) held
			where held.asserted
		) current on true
		group by block.ordinality
		having not coalesce(bool_or(current.wanted), false)
		    or count(*) filter (where not current.wanted) > 0
		order by block.ordinality
	`, blockIDs, parentIDs, BlockNodeKind, graphstore.TuplePartOf, graphstore.KindValue, "artifact", refKey, askIDs, graphstore.KindAsk)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var differences []blockParentDifference
	for rows.Next() {
		var ordinality int64
		var kinds, ids []string
		var holds bool
		if err := rows.Scan(&ordinality, &kinds, &ids, &holds); err != nil {
			return nil, err
		}
		difference := blockParentDifference{block: int(ordinality) - 1, holds: holds}
		for index, kind := range kinds {
			difference.retract = append(difference.retract, blockFarEnd{kind: kind, id: ids[index]})
		}
		differences = append(differences, difference)
	}
	return differences, rows.Err()
}

func heldCopiedFrom(ctx context.Context, q store.Queryer, refKey string, ids []string) (map[string][]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := queryAsOwner(ctx, q, store.OwnerStatesDerivedGraph, `
		select gone.id, copied.to_id
		from unnest($2::text[]) as gone (id)
		cross join lateral (`+graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_id, t.asserted`,
		`t.from_kind = '`+BlockNodeKind+`' and t.from_id = $1 || '#' || gone.id
			  and t.kind = '`+graphstore.TupleCopiedFrom+`' and t.to_kind = '`+graphstore.KindAsk+`'`)+`
		) copied
		where copied.asserted
		order by gone.id, copied.to_id
	`, refKey, ids)
	if err != nil {
		return nil, fmt.Errorf("read the copies the blocks of %s a version drops hold: %w", refKey, err)
	}
	defer rows.Close()
	held := map[string][]string{}
	for rows.Next() {
		var id, ask string
		if err := rows.Scan(&id, &ask); err != nil {
			return nil, fmt.Errorf("scan a copy a block of %s a version drops holds: %w", refKey, err)
		}
		held[id] = append(held[id], ask)
	}
	return held, rows.Err()
}

func heldDocumentBlocks(ctx context.Context, q store.Queryer, refKey string) ([]string, error) {
	rows, err := queryAsOwner(ctx, q, store.OwnerStatesDerivedGraph, `
		select substr(n.id, length($1) + 2) from graph_nodes n
		where n.kind = '`+BlockNodeKind+`' and split_part(n.id, '#', 1) collate "C" = $1
		  and n.state <> '`+graphstore.StateGone+`'
	`, refKey)
	if err != nil {
		return nil, fmt.Errorf("read which blocks of %s the store states: %w", refKey, err)
	}
	blocks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which blocks of %s the store states: %w", refKey, err)
	}
	return blocks, nil
}

func goneSinceStated(stated []string, nodes versionNodes, deleted []string) []string {
	if len(stated) == 0 {
		return nil
	}
	gone := make(map[string]struct{}, len(stated))
	for _, id := range stated {
		gone[id] = struct{}{}
	}
	for position, block := range nodes.blocks {
		if nodes.node(position) {
			delete(gone, block.ID)
		}
	}
	for _, id := range deleted {
		delete(gone, id)
	}
	return slices.Sorted(maps.Keys(gone))
}

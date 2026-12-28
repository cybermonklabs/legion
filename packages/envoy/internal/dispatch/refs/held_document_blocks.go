package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		from (
			select $7 || '#' || asked.id as from_id, asked.parent, asked.ask, asked.ordinality
			from unnest($1::text[], $2::text[], $8::text[]) with ordinality as asked (id, parent, ask)
			offset 0
		) block
		left join lateral (
			select held.to_kind, held.to_id,
			       held.to_kind = case when block.ask is not null then $9 when block.parent is null then $6 else $3 end
			       and held.to_id = case when block.ask is not null then block.ask
			                             when block.parent is null then $7 else $7 || '#' || block.parent end
			         as wanted
			from (
				`+graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = $3 and t.from_id = block.from_id and t.kind = $4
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

type heldLink struct{ kind, toKind, toID string }

func heldLinkKinds(blockRefKinds string) string {
	return `(t.kind = any(` + blockRefKinds + `) or t.kind in (` + store.QuoteLiterals(typedKinds) + `))`
}

func heldCopiedFrom(ctx context.Context, q store.Queryer, refKey string, ids []string) (map[string][]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var held map[string][]string
	err := store.AsOwnerIn(ctx, q, store.OwnerStatesDerivedGraph, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `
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
			return fmt.Errorf("read the copies the blocks of %s a version drops hold: %w", refKey, err)
		}
		defer rows.Close()
		held = map[string][]string{}
		for rows.Next() {
			var id, ask string
			if err := rows.Scan(&id, &ask); err != nil {
				return fmt.Errorf("scan a copy a block of %s a version drops holds: %w", refKey, err)
			}
			held[id] = append(held[id], ask)
		}
		return rows.Err()
	})
	return held, err
}

func heldDocumentBlocks(ctx context.Context, q store.Queryer, refKey string) (map[string][]heldLink, error) {
	var held map[string][]heldLink
	err := store.AsOwnerIn(ctx, q, store.OwnerStatesDerivedGraph, func(q store.Queryer) error {
		blockRefKinds, err := BlockRefKinds(ctx, q)
		if err != nil {
			return err
		}
		rows, err := q.Query(ctx, `
		select member.id, held.kind, held.to_kind, held.to_id
		from (
			select distinct t.from_id as id from graph_tuples t
			where t.to_kind = 'artifact' and t.to_id = $1
			  and t.kind = '`+TupleInDocument+`' and t.from_kind = '`+BlockNodeKind+`'
		) member
		cross join lateral (
			select n.state from graph_nodes n
			where n.kind = '`+BlockNodeKind+`' and n.id = member.id
			offset 0
		) node
		left join lateral (
			select current.kind, current.to_kind, current.to_id
			from (
				`+graphstore.CurrentTupleRead(`t.kind, t.to_kind, t.to_id`, `t.kind, t.to_kind, t.to_id, t.asserted`,
			`t.from_kind = '`+BlockNodeKind+`' and t.from_id = member.id
				  and t.to_kind <> '`+graphstore.KindValue+`' and `+heldLinkKinds(`$2::text[]`))+`
			) current
			where current.asserted
		) held on true
		where node.state <> '`+graphstore.StateGone+`'
		order by member.id, held.kind, held.to_kind, held.to_id
	`, refKey, blockRefKinds)
		if err != nil {
			return fmt.Errorf("read what the store states of the blocks of %s: %w", refKey, err)
		}
		defer rows.Close()
		prefix := refKey + "#"
		held = map[string][]heldLink{}
		for rows.Next() {
			var address string
			var kind, toKind, toID *string
			if err := rows.Scan(&address, &kind, &toKind, &toID); err != nil {
				return fmt.Errorf("scan what the store states of a block of %s: %w", refKey, err)
			}
			id, ours := strings.CutPrefix(address, prefix)
			if !ours {
				continue
			}
			links := held[id]
			if kind != nil {
				links = append(links, heldLink{kind: *kind, toKind: *toKind, toID: *toID})
			}
			held[id] = links
		}
		return rows.Err()
	})
	return held, err
}

func goneSinceStated(held map[string][]heldLink, nodes []model.ArtifactBlock, deleted []string) []string {
	if len(held) == 0 {
		return nil
	}
	holds := make(map[string]struct{}, len(nodes)+len(deleted))
	for _, block := range nodes {
		holds[block.ID] = struct{}{}
	}
	for _, id := range deleted {
		holds[id] = struct{}{}
	}
	var gone []string
	for id := range held {
		if _, kept := holds[id]; !kept {
			gone = append(gone, id)
		}
	}
	slices.Sort(gone)
	return gone
}

func unheldLinks(held map[string][]heldLink, refKey string, pairs []blockPair, stated []graphstore.UncausedTuple, at time.Time, writer model.Actor) []graphstore.UncausedTuple {
	if len(held) == 0 {
		return nil
	}
	type blockLink struct {
		blockID string
		link    heldLink
	}
	kept := make(map[blockLink]struct{}, len(pairs)+len(stated))
	for _, pair := range pairs {
		kept[blockLink{pair.blockID, heldLink{pair.kind, pair.target.Kind, pair.target.ID}}] = struct{}{}
	}
	prefix := refKey + "#"
	for _, tuple := range stated {
		if id, ours := strings.CutPrefix(tuple.FromID, prefix); ours && !tuple.Asserted {
			kept[blockLink{id, heldLink{tuple.Kind, tuple.ToKind, tuple.ToID}}] = struct{}{}
		}
	}
	var retracted []graphstore.UncausedTuple
	for _, id := range slices.Sorted(maps.Keys(held)) {
		for _, link := range held[id] {
			if _, ok := kept[blockLink{id, link}]; ok {
				continue
			}
			retracted = append(retracted, graphstore.UncausedTuple{Tuple: graphstore.Tuple{
				FromKind: BlockNodeKind, FromID: blockNodeAddress(refKey, id), Kind: link.kind,
				ToKind: link.toKind, ToID: link.toID,
				At: at, Who: writer, Asserted: false,
			}, Cited: true})
		}
	}
	return retracted
}

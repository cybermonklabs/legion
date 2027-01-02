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
			select block.ordinality, block.parent, block.ask, $7 || '#' || block.id as address
			from unnest($1::text[], $2::text[], $8::text[]) with ordinality as block (id, parent, ask)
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
		`t.from_kind = $3 and t.from_id = block.address and t.kind = $4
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

func heldDocumentBlocks(ctx context.Context, q store.Queryer, refKey string) (map[string][]heldLink, error) {
	blockRefKinds, err := readAsOwner(ctx, q, store.OwnerStatesDerivedGraph, func(q store.Queryer) ([]string, error) {
		return BlockRefKinds(ctx, q)
	})
	if err != nil {
		return nil, err
	}
	rows, err := queryAsOwner(ctx, q, store.OwnerStatesDerivedGraph, `
		select member.id, held.kind, held.to_kind, held.to_id
		from (
			select n.id from graph_nodes n
			where n.kind = '`+BlockNodeKind+`' and split_part(n.id, '#', 1) collate "C" = $1
			  and n.state <> '`+graphstore.StateGone+`'
		) member
		left join lateral (
			select current.kind, current.to_kind, current.to_id
			from (
				`+graphstore.CurrentTupleRead(`t.kind, t.to_kind, t.to_id`, `t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = '`+BlockNodeKind+`' and t.from_id = member.id
				  and t.to_kind <> '`+graphstore.KindValue+`' and `+heldLinkKinds(`$2::text[]`))+`
			) current
			where current.asserted
		) held on true
		order by member.id, held.kind, held.to_kind, held.to_id
	`, refKey, blockRefKinds)
	if err != nil {
		return nil, fmt.Errorf("read what the store states of the blocks of %s: %w", refKey, err)
	}
	defer rows.Close()
	prefix := refKey + "#"
	held := map[string][]heldLink{}
	for rows.Next() {
		var address string
		var kind, toKind, toID *string
		if err := rows.Scan(&address, &kind, &toKind, &toID); err != nil {
			return nil, fmt.Errorf("scan what the store states of a block of %s: %w", refKey, err)
		}
		id := strings.TrimPrefix(address, prefix)
		links := held[id]
		if kind != nil {
			links = append(links, heldLink{kind: *kind, toKind: *toKind, toID: *toID})
		}
		held[id] = links
	}
	return held, rows.Err()
}

func goneSinceStated(held map[string][]heldLink, nodes versionNodes, deleted []string) []string {
	if len(held) == 0 {
		return nil
	}
	gone := make(map[string]struct{}, len(held))
	for id := range held {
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
		kept[blockLink{pair.blockID, heldLink{pair.kind.String(), pair.target.Kind, pair.target.ID}}] = struct{}{}
	}
	prefix := refKey + "#"
	for _, tuple := range stated {
		if id, ours := strings.CutPrefix(tuple.FromID, prefix); ours && !tuple.Asserted {
			kept[blockLink{id, heldLink{tuple.Name(), tuple.ToKind, tuple.ToID}}] = struct{}{}
		}
	}
	var retracted []graphstore.UncausedTuple
	for _, id := range slices.Sorted(maps.Keys(held)) {
		for _, link := range held[id] {
			if _, ok := kept[blockLink{id, link}]; ok {
				continue
			}
			retracted = append(retracted, retractedLink(BlockNodeKind, blockNodeAddress(refKey, id), graphstore.WithdrawnLink(link.kind), Target{Kind: link.toKind, ID: link.toID}, at, writer))
		}
	}
	return retracted
}

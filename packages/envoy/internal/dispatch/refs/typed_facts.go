package refs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (f *TypedFacts) readHeld(ctx context.Context, q store.Queryer, sources TypedSources) error {
	refKey := f.document.RefKey
	addresses := make([]string, 0, len(f.typed))
	for _, id := range f.typed {
		if blockIDFits(refKey, id) {
			addresses = append(addresses, blockNodeAddress(refKey, id))
		}
	}
	f.held = make(map[string]map[string]heldTie, len(addresses))
	f.heldNodes = make(map[string]heldNode, len(addresses))
	if len(addresses) > 0 {
		kinds := append([]string{graphstore.TupleDecidedBy, graphstore.TupleAuthoredBy}, decisionValues[:]...)
		if err := store.AsOwnerIn(ctx, q, store.OwnerStatesDerivedGraph, func(q store.Queryer) error {
			rows, err := q.Query(ctx, `
			select typed.address, n.supertag, n.state, t.kind, t.to_kind, t.to_id, t.asserted, decided.who
			from unnest($2::text[]) as typed (address)
			left join graph_nodes n on n.kind = $1 and n.id = typed.address
			left join lateral (
				select distinct on (h.kind) h.kind, h.to_kind, h.to_id, h.asserted
				from graph_tuples h
				where h.from_kind = $1 and h.from_id = typed.address and h.kind = any($3::text[])
				order by h.kind, h.seq desc
			) t on true
			left join lateral (
				select d.who from graph_tuples d
				where t.kind = '`+graphstore.TupleDecidedBy+`' and d.from_kind = $1 and d.from_id = typed.address
					and d.kind = '`+graphstore.TupleDecidedBy+`' and d.to_kind <> '`+graphstore.KindValue+`'
					and d.to_kind = t.to_kind and d.to_id = t.to_id and d.asserted
				order by d.seq desc limit 1
			) decided on true
		`, BlockNodeKind, addresses, kinds)
			if err != nil {
				return fmt.Errorf("read what the store holds of the decisions and readings of %s: %w", refKey, err)
			}
			defer rows.Close()
			for rows.Next() {
				var address string
				var supertag, state, kind, toKind, toID *string
				var asserted *bool
				var who *model.Actor
				if err := rows.Scan(&address, &supertag, &state, &kind, &toKind, &toID, &asserted, &who); err != nil {
					return fmt.Errorf("scan what the store holds of a decision or a reading of %s: %w", refKey, err)
				}
				if supertag != nil && state != nil {
					f.heldNodes[address] = heldNode{supertag: *supertag, state: *state}
				}
				if kind == nil {
					continue
				}
				if f.held[address] == nil {
					f.held[address] = map[string]heldTie{}
				}
				f.held[address][*kind] = heldTie{toKind: *toKind, toID: *toID, who: who, asserted: *asserted}
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("read what the store holds of the decisions and readings of %s: %w", refKey, err)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	var unauthored []string
	for _, decision := range f.decisions {
		if !f.serverDecided || !blockIDFits(refKey, decision.id) {
			continue
		}
		if held, stated := f.held[blockNodeAddress(refKey, decision.id)][graphstore.TupleDecidedBy]; stated {
			f.decide(decision.id, Target{Kind: held.toKind, ID: held.toID}, held.who)
		} else {
			unauthored = append(unauthored, decision.id)
		}
	}
	for _, reading := range f.readings {
		if !blockIDFits(refKey, reading) {
			continue
		}
		if _, stated := f.held[blockNodeAddress(refKey, reading)][graphstore.TupleAuthoredBy]; !stated {
			unauthored = append(unauthored, reading)
		}
	}
	if len(unauthored) == 0 || sources.Authors == nil {
		return nil
	}
	authors, err := sources.Authors(unauthored)
	if err != nil {
		return fmt.Errorf("read who introduced the decisions and readings of %s: %w", refKey, err)
	}
	for _, id := range unauthored {
		actor, named := authors[id]
		kind, authorID, proved := graphstore.AuthorOf(actor)
		if !named || !proved || !graphstore.AddressFits(authorID) {
			continue
		}
		if f.authored == nil {
			f.authored = map[string]model.Actor{}
		}
		f.authored[id] = actor
		if f.supertags[id] == decisionType {
			f.decide(id, Target{Kind: kind, ID: authorID}, &actor)
		}
	}
	return nil
}

// decide names who made the decision id. An actor that is not the decider signed the tie as the first author of a version,
// which says nothing of the project the decider worked for.
func (f *TypedFacts) decide(id string, by Target, actor *model.Actor) {
	if actor != nil {
		if kind, author, _ := graphstore.AuthorOf(*actor); by != (Target{Kind: kind, ID: author}) {
			actor = nil
		}
	}
	if f.decidedBy == nil {
		f.decidedBy = map[string]decider{}
	}
	f.decidedBy[id] = decider{target: by, actor: actor}
}

func (f TypedFacts) supertag(id, typ string) string {
	if f.read {
		if supertag, typed := f.supertags[id]; typed {
			return supertag
		}
		return BlockSupertag
	}
	switch typ {
	case decisionType, readingType:
		return typ
	}
	return BlockSupertag
}

func (f TypedFacts) withTies(pointers []Pointer) []Pointer {
	if len(f.ties) == 0 {
		return pointers
	}
	return slices.Concat(pointers, f.ties)
}

func (f TypedFacts) pairs(pairs []blockPair) []blockPair {
	if !f.read {
		return pairs
	}
	kept := make([]blockPair, 0, len(pairs)+len(f.decidedBy))
	for _, pair := range pairs {
		if _, foreign := f.foreign[tieKey{block: pair.blockID, kind: pair.kind, target: pair.target}]; foreign {
			continue
		}
		if pair.kind == TupleShaped {
			if ask, onAsk := f.askBlocks[pair.blockID]; onAsk {
				if ask == "" {
					continue
				}
				pair.nodeKind, pair.nodeAddress = graphstore.KindAsk, ask
			}
		}
		kept = append(kept, pair)
	}
	for _, decision := range f.decisions {
		if by, decided := f.decidedBy[decision.id]; decided {
			kept = append(kept, blockPair{blockID: decision.id, kind: graphstore.TupleDecidedBy, target: by.target, writer: by.actor})
		}
	}
	return kept
}

func (f TypedFacts) typedPairs() []blockPair {
	paired, _ := pointerPairs(f.nodes, slices.Concat(f.shaped, f.ties))
	return f.pairs(paired)
}

func (f TypedFacts) typedScope() *pairScope {
	blocks := make([]string, 0, len(f.decisions)+len(f.askBlocks))
	for _, decision := range f.decisions {
		blocks = append(blocks, decision.id)
	}
	for id := range f.askBlocks {
		blocks = append(blocks, id)
	}
	slices.Sort(blocks)
	return &pairScope{kinds: typedKinds, blocks: blocks}
}

func (s *pairScope) holding(index BlockIndex) *pairScope {
	blocks := slices.Clone(s.blocks)
	for _, link := range index.links {
		if slices.Contains(s.kinds, link.kind) {
			blocks = append(blocks, link.blockID)
		}
	}
	slices.Sort(blocks)
	return &pairScope{kinds: s.kinds, blocks: slices.Compact(blocks)}
}

func (f TypedFacts) indexedFacts(versionAt time.Time, written []graphstore.Node) ([]graphstore.Node, []graphstore.Tuple) {
	if !f.read {
		return nil, nil
	}
	refKey := f.document.RefKey
	writes := make(map[string]struct{}, len(written))
	for _, node := range written {
		writes[node.ID] = struct{}{}
	}
	var nodes []graphstore.Node
	for _, id := range f.typed {
		if !blockIDFits(refKey, id) {
			continue
		}
		address := blockNodeAddress(refKey, id)
		held, holds := f.heldNodes[address]
		if !holds || held.supertag == f.supertags[id] && held.state != graphstore.StateGone {
			continue
		}
		if _, indexed := writes[address]; indexed {
			continue
		}
		nodes = append(nodes, blockNode(address, f.document, versionAt, graphstore.StateLive, f.supertags[id], false))
	}
	authors, tuples := f.typedValues(versionAt)
	return append(nodes, authors...), tuples
}

func (f TypedFacts) typedValues(versionAt time.Time) ([]graphstore.Node, []graphstore.Tuple) {
	refKey, writer := f.document.RefKey, f.document.Writer
	var nodes []graphstore.Node
	var tuples []graphstore.Tuple
	authors := map[Target]struct{}{}
	author := func(address string, actor model.Actor) []graphstore.Tuple {
		authorNodes, stated, named := graphstore.AuthorFacts(BlockNodeKind, address, actor, versionAt, graphstore.NoEvent)
		if !named {
			return nil
		}
		key := Target{Kind: authorNodes[0].Kind, ID: authorNodes[0].ID}
		if _, written := authors[key]; !written {
			authors[key] = struct{}{}
			nodes = append(nodes, authorNodes...)
			tuples = append(tuples, stated[1:]...)
		}
		return stated[:1]
	}
	for _, decision := range f.decisions {
		if !blockIDFits(refKey, decision.id) {
			continue
		}
		address := blockNodeAddress(refKey, decision.id)
		if actor, authored := f.authored[decision.id]; authored {
			author(address, actor)
		}
		held := f.held[address]
		for index, kind := range decisionValues {
			stored, value := held[kind], decision.values[index]
			switch {
			case value != nil && (!stored.asserted || stored.toID != *value):
				tuples = append(tuples, valueTuple(address, kind, *value, versionAt, writer, true))
			case value == nil && stored.asserted:
				tuples = append(tuples, valueTuple(address, kind, stored.toID, versionAt, writer, false))
			}
		}
	}
	for _, reading := range f.readings {
		if actor, authored := f.authored[reading]; authored && blockIDFits(refKey, reading) {
			tuples = append(tuples, author(blockNodeAddress(refKey, reading), actor)...)
		}
	}
	return nodes, tuples
}

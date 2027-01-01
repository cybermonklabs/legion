package graphstore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	TupleAnswerState = "answer_state"
	TupleAnswer      = "answer"
	TupleSelected    = "selected"
	TupleAnsweredAt  = "answered_at"
	TupleAnswerAct   = "answer_act"
	TupleResolution  = "resolution"
	TupleAnsweredBy  = "answered_by"
	TupleDecidedBy   = "decided_by"
	TupleFollowedBy  = "followed_by"
	TupleCopiedFrom  = "copied_from"
	TupleRemovedBy   = "removed_by"
)

type AskPlaces struct {
	Anchor, Owner, Document string
}

func (p AskPlaces) Fit() bool {
	return AddressFits(p.Anchor) && AddressFits(p.Owner) && AddressFits(p.Document)
}

func ReadAskPlaces(ctx context.Context, q store.Queryer, anchor, owner, block *string) (AskPlaces, error) {
	var places AskPlaces
	if anchor == nil && owner == nil && block == nil {
		return places, nil
	}
	if err := q.QueryRow(ctx, `
		select coalesce((select ref_key from artifacts where id = $1::uuid), ''),
		       coalesce((select ref_key from artifacts where id = $2::uuid), ''),
		       coalesce((select ref_key from artifacts where id = $3::uuid), '')
	`, anchor, owner, block).Scan(&places.Anchor, &places.Owner, &places.Document); err != nil {
		return AskPlaces{}, fmt.Errorf("read the documents of an ask: %w", err)
	}
	return places, nil
}

func AskFacts(id, project string, parties []string, author model.Actor, at time.Time, event int64, places AskPlaces) (nodes []Node, tuples []Tuple, marked bool) {
	node := AskNode(id, project, parties, author, at)
	node.SourceEvent = event
	nodes = []Node{node}
	if marked = places.Fit(); marked {
		for _, relation := range askRelations(places) {
			if relation.address == "" {
				continue
			}
			tuples = append(tuples, Tuple{
				FromKind: KindAsk, FromID: id, Kind: relation.kind,
				ToKind: KindArtifact, ToID: relation.address,
				At: at, Who: author, SourceEvent: event, Asserted: true,
			})
		}
	}
	if authors, facts, named := AuthorFacts(KindAsk, id, author, at, event); named {
		nodes = append(nodes, authors...)
		tuples = append(tuples, facts...)
	}
	return nodes, tuples, marked
}

func AskClaims(id string, places AskPlaces, who model.Actor, at time.Time, event int64) []Claim {
	relations := askRelations(places)
	claims := make([]Claim, 0, len(relations))
	for _, relation := range relations {
		claims = append(claims, Claim{
			FromKind: KindAsk, FromID: id, Kind: relation.kind,
			ToKind: KindArtifact, ToID: relation.address,
			At: at, Who: who, SourceEvent: event,
		})
	}
	return claims
}

func askRelations(places AskPlaces) [3]struct{ kind, address string } {
	return [3]struct{ kind, address string }{
		{TupleAnchoredTo, places.Anchor}, {TupleOwnedBy, places.Owner}, {TuplePartOf, places.Document},
	}
}

func AskRowNode(id string, marked bool) (nodeKind, nodeAddress *string) {
	if !marked {
		return nil, nil
	}
	kind := KindAsk
	return &kind, &id
}

// PlacedUnder is the part_of tuple that stands an ask or a comment under the node of its issue's
// conversation tree it was written under: the issue itself, or an ask, a comment, a message or
// another node of that issue. An ask's other part_of is the document its block stands in
// (askRelations), which an ask in a document's text holds; such an ask takes no place in the tree.
// AskClaims retracts every other part_of of its ask, and only the restore of an ask block in a
// document calls it, so it never reaches an ask that holds this tuple.
func PlacedUnder(kind, id, toKind, toID string, who model.Actor, at time.Time, event int64) Tuple {
	return Tuple{
		FromKind: kind, FromID: id, Kind: TuplePartOf, ToKind: toKind, ToID: toID,
		At: at, Who: who, SourceEvent: event, Asserted: true,
	}
}

// TupleRespondsTo is the link from an ask or a comment to the earlier ask or comment of its issue
// that it responds to, which stood right under the same node of the conversation tree when the
// link was written. A row holds one link: its newest responds_to tuple, where that is asserted.
const TupleRespondsTo = "responds_to"

// RespondedTo is the responds_to tuple from the ask or comment kind/id to the ask or comment
// toKind/toID.
func RespondedTo(kind, id, toKind, toID string, who model.Actor, at time.Time, event int64) Tuple {
	return Tuple{
		FromKind: kind, FromID: id, Kind: TupleRespondsTo, ToKind: toKind, ToID: toID,
		At: at, Who: who, SourceEvent: event, Asserted: true,
	}
}

// RespondsToSQL reads the ask or comment that the row kind/id responds to, as to_kind and to_id:
// no row where its newest responds_to tuple is not asserted or it has none.
func RespondsToSQL(kind, id string) string {
	return `select v.to_kind, v.to_id from (
			select t.to_kind, t.to_id, t.asserted from graph_tuples t
			where t.from_kind = ` + kind + ` and t.from_id = ` + id + ` and t.kind = '` + TupleRespondsTo + `'
			order by t.seq desc limit 1
		) v where v.asserted`
}

// RespondsToOf reads the link (TupleRespondsTo) of each node of ends that holds one: the ask or
// comment it names, by the node.
func RespondsToOf(ctx context.Context, q store.Queryer, ends [][2]string) (map[[2]string][2]string, error) {
	kinds, ids := make([]string, len(ends)), make([]string, len(ends))
	for i, end := range ends {
		kinds[i], ids[i] = end[0], end[1]
	}
	rows, err := q.Query(ctx, `select e.kind, e.id, r.to_kind, r.to_id
		from unnest($1::text[], $2::text[]) e(kind, id)
		cross join lateral (`+RespondsToSQL(`e.kind`, `e.id`)+`) r`, kinds, ids)
	if err != nil {
		return nil, fmt.Errorf("read the links of %d nodes: %w", len(ends), err)
	}
	links := map[[2]string][2]string{}
	var from, to [2]string
	if _, err := pgx.ForEachRow(rows, []any{&from[0], &from[1], &to[0], &to[1]}, func() error {
		links[from] = to
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the links of %d nodes: %w", len(ends), err)
	}
	return links, nil
}

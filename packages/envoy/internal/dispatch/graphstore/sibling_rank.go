package graphstore

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// treeUnderKinds are the kinds a node of an issue's conversation tree stands under by part_of, and
// treePlacedKinds the kinds that stand under one by part_of.
const (
	treePlacedKinds = `'` + KindAsk + `', '` + KindComment + `', '` + KindMessage + `', '` + KindRequirement + `', '` + KindCheck + `', '` + KindConstraint + `'`
	treeUnderKinds  = `'` + KindIssue + `', ` + treePlacedKinds
)

func treePost(kind, id, of string) string {
	return `(case when ` + kind + ` = '` + of + `' then ` + id + ` end)::uuid`
}

// treeReplied is true where the post kind/id stands under a post by its reply columns, which win
// over its part_of: a comment's answers, reply_to or ask_id, a message's in_reply_to.
func treeReplied(kind, id string) string {
	return `(exists (select from comments c where c.id = ` + treePost(kind, id, KindComment) + `
			and (c.answers is not null or c.reply_to is not null or c.ask_id is not null))
		or exists (select from messages m where m.id = ` + treePost(kind, id, KindMessage) + ` and m.in_reply_to is not null))`
}

// treePlacedUnder is the node the newest current part_of of kind/id names among the kinds a node
// stands under, as kind || '/' || id; null where it has none.
func treePlacedUnder(kind, id string) string {
	return `(select p.to_kind || '/' || p.to_id from (
			` + CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
		`t.from_kind = `+kind+` and t.from_id = `+id+` and t.kind = '`+TuplePartOf+`'
				and t.to_kind <> '`+KindValue+`' and t.to_kind in (`+treeUnderKinds+`)`) + `
		) p
		where p.asserted
		order by p.seq desc
		limit 1)`
}

// siblingsSQL lists each node that stands right under the node $1/$2 of an issue's conversation
// tree, the tree's roots where $1 is issue and $2 the issue's key, with its place
// (SiblingPlaceSQL): the replies by answers, reply_to (with no answers) and ask_id (with neither),
// and by in_reply_to; the nodes whose newest current part_of names it and that no reply column
// places elsewhere; and under the issue, each ask, comment and message of the issue that stands
// under nothing, whether or not the read shows it. The read of the tree shows a part of these, in
// the same order.
var siblingsSQL = `with below(kind, id, made_at) as (
	select '` + KindComment + `'::text, r.id::text, r.created_at from comments r
	where r.answers = ` + treePost("$1::text", "$2::text", KindComment) + `
	union all
	select '` + KindComment + `', r.id::text, r.created_at from comments r
	where r.reply_to = ` + treePost("$1::text", "$2::text", KindComment) + ` and r.answers is null
	union all
	select '` + KindComment + `', r.id::text, r.created_at from comments r
	where r.ask_id = ` + treePost("$1::text", "$2::text", KindAsk) + ` and r.answers is null and r.reply_to is null
	union all
	select '` + KindMessage + `', r.id::text, r.created_at from messages r
	where r.in_reply_to = ` + treePost("$1::text", "$2::text", KindMessage) + `
	union all
	select '` + KindAsk + `', r.id::text, r.created_at from asks r
	where $1::text = '` + KindIssue + `' and r.issue_key = $2::text and ` + treePlacedUnder(`'`+KindAsk+`'`, `r.id::text`) + ` is null
	union all
	select '` + KindComment + `', r.id::text, r.created_at from comments r
	where $1::text = '` + KindIssue + `' and r.issue_key = $2::text
		and r.answers is null and r.reply_to is null and r.ask_id is null
		and ` + treePlacedUnder(`'`+KindComment+`'`, `r.id::text`) + ` is null
	union all
	select '` + KindMessage + `', r.id::text, r.created_at from messages r
	where $1::text = '` + KindIssue + `' and r.issue_key = $2::text and r.in_reply_to is null
		and ` + treePlacedUnder(`'`+KindMessage+`'`, `r.id::text`) + ` is null
	union all
	select placed.from_kind, placed.from_id, coalesce(
		(select c.created_at from comments c where c.id = ` + treePost("placed.from_kind", "placed.from_id", KindComment) + `),
		(select a.created_at from asks a where a.id = ` + treePost("placed.from_kind", "placed.from_id", KindAsk) + `),
		(select m.created_at from messages m where m.id = ` + treePost("placed.from_kind", "placed.from_id", KindMessage) + `),
		(select n.made_at from graph_nodes n where n.kind = placed.from_kind and n.id = placed.from_id))
	from (
		` + CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = $1::text and t.to_id = $2::text and t.kind = '`+TuplePartOf+`'
			and t.to_kind <> '`+KindValue+`' and t.from_kind in (`+treePlacedKinds+`)`) + `
	) placed
	where placed.asserted and not ` + treeReplied("placed.from_kind", "placed.from_id") + `
		and ` + treePlacedUnder("placed.from_kind", "placed.from_id") + ` = $1::text || '/' || $2::text
)
select b.kind, b.id, ` + SiblingPlaceSQL(`(select case when v.asserted then v.to_id end from graph_tuples v
		where v.from_kind = b.kind and v.from_id = b.id and v.kind = '`+AttributeRank+`' and v.to_kind = '`+KindValue+`'
		order by v.seq desc limit 1)`, `b.made_at`, `b.id`) + `
from below b`

// Sibling is a node that stands right under a node of an issue's conversation tree, and its place
// there (SiblingPlaceSQL).
type Sibling struct{ Kind, ID, Place string }

// Siblings reads the nodes that stand right under parentKind/parentID of the issue's conversation
// tree, or the tree's roots where parentKind is issue and parentID the issue's key (siblingsSQL).
func Siblings(ctx context.Context, q store.Queryer, parentKind, parentID string) ([]Sibling, error) {
	rows, err := q.Query(ctx, siblingsSQL, parentKind, parentID)
	if err != nil {
		return nil, fmt.Errorf("read the nodes under %s/%s: %w", parentKind, parentID, err)
	}
	var siblings []Sibling
	var sibling Sibling
	if _, err := pgx.ForEachRow(rows, []any{&sibling.Kind, &sibling.ID, &sibling.Place}, func() error {
		siblings = append(siblings, sibling)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the nodes under %s/%s: %w", parentKind, parentID, err)
	}
	return siblings, nil
}

// TreePlace is where a write puts a node of an issue's conversation tree: under the node
// ParentKind/ParentID, right after the node AfterKind/AfterID that stands under it, or first under
// it where After names the parent itself, or after every node under it where After is empty.
type TreePlace struct{ ParentKind, ParentID, AfterKind, AfterID string }

// First reports whether the place is the first under its parent.
func (p TreePlace) First() bool { return p.AfterKind == p.ParentKind && p.AfterID == p.ParentID }

// PlaceRank is the rank that stands the node selfKind/selfID, written at at, at place: a key
// between the place of the node it comes after (none for the first place) and the place of the
// next node under the parent, every node under the parent but itself counted. Where no node comes
// next, the key stays among the places of nodes with no rank, so that a node written later with
// no wish for its place still comes after it: right above the node it comes after and below the
// least time place above that node's place (nextTimePlace), even where that node was made by a
// clock ahead of this one; or, first under a parent with no node under it, the key rank.Between
// makes below its own time place, one digit below that place's first, which every time place of
// this millennium sorts after. found is false where After names no node that stands under the
// parent.
func PlaceRank(ctx context.Context, q store.Queryer, place TreePlace, selfKind, selfID string, at time.Time) (key string, found bool, err error) {
	siblings, err := Siblings(ctx, q, place.ParentKind, place.ParentID)
	if err != nil {
		return "", false, err
	}
	lower, upper, found := "", "", place.First()
	for _, sibling := range siblings {
		if sibling.Kind == place.AfterKind && sibling.ID == place.AfterID && !(sibling.Kind == selfKind && sibling.ID == selfID) {
			lower, found = sibling.Place, true
		}
	}
	if place.AfterKind == "" {
		found = true
		for _, sibling := range siblings {
			if !(sibling.Kind == selfKind && sibling.ID == selfID) && sibling.Place > lower {
				lower = sibling.Place
			}
		}
	}
	if !found {
		return "", false, nil
	}
	for _, sibling := range siblings {
		if sibling.Kind == selfKind && sibling.ID == selfID {
			continue
		}
		if sibling.Place > lower && (upper == "" || sibling.Place < upper) {
			upper = sibling.Place
		}
	}
	if upper == "" {
		upper = SiblingPlaceTime(at, selfID)
		if lower != "" {
			// No key lies between lower and lower followed by one '0', so where nextTimePlace is
			// that, the key takes the time place after it: no node holds either but by chance.
			for bound, more := nextTimePlace(lower); ; bound, more = nextTimePlace(bound) {
				if upper = bound; !more || rank.Fits(lower, upper) {
					break
				}
			}
		}
	}
	if !rank.Fits(lower, upper) {
		return "", false, fmt.Errorf("no rank fits between the places %q and %q under %s/%s", lower, upper, place.ParentKind, place.ParentID)
	}
	return rank.Between(lower, upper), true, nil
}

// A time place (SiblingPlaceTime) is timePlaceLength characters long: timePlaceDigits decimal
// digits of a UTC time, then the lower-case hex digits of a uuid.
const (
	timePlaceDigits = 20
	timePlaceLength = timePlaceDigits + 32
)

// nextTimePlace is the least string of a time place's shape (timePlaceDigits decimal digits, then
// hex digits up to timePlaceLength) that sorts after place byte by byte, so that no time place lies
// between place and it; more is false, and next "", where no string of that shape sorts after it.
func nextTimePlace(place string) (next string, more bool) {
	digits := func(at int) string {
		if at < timePlaceDigits {
			return "0123456789"
		}
		return "0123456789abcdef"
	}
	shaped := 0
	for shaped < len(place) && shaped < timePlaceLength && strings.IndexByte(digits(shaped), place[shaped]) >= 0 {
		shaped++
	}
	if shaped == len(place) && shaped < timePlaceLength {
		return place + strings.Repeat("0", timePlaceLength-shaped), true
	}
	for at := min(shaped, len(place)-1, timePlaceLength-1); at >= 0; at-- {
		for _, digit := range []byte(digits(at)) {
			if digit > place[at] {
				return place[:at] + string(digit) + strings.Repeat("0", timePlaceLength-at-1), true
			}
		}
	}
	return "", false
}

// RankTuple is the rank value tuple that stands kind/id at the place key among its siblings.
func RankTuple(kind, id, key string, who model.Actor, at time.Time, event int64) Tuple {
	return Tuple{FromKind: kind, FromID: id, Kind: AttributeRank, ToKind: KindValue, ToID: key, At: at, Who: who, SourceEvent: event, Asserted: true}
}

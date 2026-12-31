package graphstore

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ConversationValue is a value of a requirement or a check, and who wrote it.
type ConversationValue struct {
	Value string
	Who   model.Actor
}

// ConversationLink is a part_of or a serves of a requirement or a check, and who wrote it.
type ConversationLink struct {
	Kind, ToKind, ToID string
	Who                model.Actor
}

func (l ConversationLink) same(other ConversationLink) bool {
	return l.Kind == other.Kind && l.ToKind == other.ToKind && l.ToID == other.ToID
}

// ConversationVersion is one wording of a requirement or a check: its text, its fields and its place
// by the name of their value tuple, and the node it stands under and the requirements it serves, in
// the order they were written.
type ConversationVersion struct {
	Values map[string]ConversationValue
	Links  []ConversationLink
}

// Text is the version's text.
func (v ConversationVersion) Text() string { return v.Values[AttributeText].Value }

// Parent is the kind and the id of the node the version stands under.
func (v ConversationVersion) Parent() (kind, id string) {
	for _, link := range v.Links {
		if link.Kind == TuplePartOf {
			kind, id = link.ToKind, link.ToID
		}
	}
	return kind, id
}

// Serves is the ids of the requirements the version serves.
func (v ConversationVersion) Serves() []string {
	var served []string
	for _, link := range v.Links {
		if link.Kind == TupleServes {
			served = append(served, link.ToID)
		}
	}
	return served
}

// Same reports whether v and other hold the same values and the same links, whoever wrote them.
func (v ConversationVersion) Same(other ConversationVersion) bool {
	return maps.EqualFunc(v.Values, other.Values, func(a, b ConversationValue) bool { return a.Value == b.Value }) &&
		len(v.Links) == len(other.Links) &&
		!slices.ContainsFunc(v.Links, func(link ConversationLink) bool { return !slices.ContainsFunc(other.Links, link.same) })
}

func (v ConversationVersion) clone() ConversationVersion {
	return ConversationVersion{Values: maps.Clone(v.Values), Links: slices.Clone(v.Links)}
}

func (v *ConversationVersion) apply(tuple wordingTuple) {
	link := ConversationLink{Kind: tuple.Kind, ToKind: tuple.ToKind, ToID: tuple.ToID, Who: tuple.Who}
	switch {
	case tuple.ToKind == KindValue && tuple.Asserted:
		if v.Values == nil {
			v.Values = map[string]ConversationValue{}
		}
		v.Values[tuple.Kind] = ConversationValue{Value: tuple.ToID, Who: tuple.Who}
	case tuple.ToKind == KindValue:
		delete(v.Values, tuple.Kind)
	case tuple.Asserted && slices.ContainsFunc(v.Links, link.same):
	case tuple.Asserted:
		v.Links = append(v.Links, link)
	default:
		v.Links = slices.DeleteFunc(v.Links, link.same)
	}
}

func (v ConversationVersion) with(tuples []*Tuple) ConversationVersion {
	after := v.clone()
	for _, tuple := range tuples {
		after.apply(wordingTuple{Kind: tuple.Kind, ToKind: tuple.ToKind, ToID: tuple.ToID, Asserted: tuple.Asserted, Who: tuple.Who})
	}
	return after
}

// ChangesTo is the tuples of the node kind/id that turn v into to: each value and link of to keeps
// the writer to names, and clears takes back what to does not hold.
func (v ConversationVersion) ChangesTo(to ConversationVersion, kind, id string, clears model.Actor) []Tuple {
	var changes []Tuple
	add := func(name, toKind, toID string, who model.Actor, asserted bool) {
		changes = append(changes, Tuple{FromKind: kind, FromID: id, Kind: name, ToKind: toKind, ToID: toID, Who: who, SourceEvent: NoEvent, Asserted: asserted})
	}
	for _, link := range v.Links {
		if !slices.ContainsFunc(to.Links, link.same) {
			add(link.Kind, link.ToKind, link.ToID, clears, false)
		}
	}
	for _, link := range to.Links {
		if !slices.ContainsFunc(v.Links, func(held ConversationLink) bool { return reflect.DeepEqual(held, link) }) {
			add(link.Kind, link.ToKind, link.ToID, link.Who, true)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(v.Values)) {
		if _, kept := to.Values[name]; !kept {
			add(name, KindValue, v.Values[name].Value, clears, false)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(to.Values)) {
		if value := to.Values[name]; !reflect.DeepEqual(v.Values[name], value) {
			add(name, KindValue, value.Value, value.Who, true)
		}
	}
	return changes
}

// ConversationChange is a change a writer without approve made of a requirement or a check a person
// had accepted: the accepted version, the version the change proposes, and who began it.
type ConversationChange struct {
	Accepted, Proposed ConversationVersion
	By                 model.Actor
	shared             bool
}

// OwnedBy reports whether writer wrote the whole change, as ConversationStateRefusal judges a
// node's own writer.
func (c ConversationChange) OwnedBy(writer model.Actor) bool {
	return !c.shared && sameWriter(c.By, writer)
}

// ConversationWording says what of a requirement or a check is in force (ReadConversationWording).
// Current is its newest version. Waiting is the change that waits beside the version a person
// accepted, which stays in force: it is nil where the newest version is the only one, accepted or
// not. Decided is the change a settle or a reject ended last, while the node still holds the version
// that decision left.
type ConversationWording struct {
	Current          ConversationVersion
	Waiting, Decided *ConversationChange
}

type wordingTuple struct {
	Kind     string      `json:"kind"`
	ToKind   string      `json:"to_kind"`
	ToID     string      `json:"to_id"`
	Asserted bool        `json:"asserted"`
	Who      model.Actor `json:"who"`
}

// ConversationLogSQL reads the tuples of the requirement or check kind/id that
// ReadConversationWording takes, oldest first, as one JSON array.
func ConversationLogSQL(kind, id string) string {
	return `(select coalesce(jsonb_agg(jsonb_build_object('kind', logged.kind, 'to_kind', logged.to_kind, 'to_id', logged.to_id,
			'asserted', logged.asserted, 'who', logged.who) order by logged.seq), '[]'::jsonb)
		from graph_tuples logged
		where logged.from_kind = ` + kind + ` and logged.from_id = ` + id + `
		  and (logged.to_kind = '` + KindValue + `' or logged.kind in ('` + TuplePartOf + `', '` + TupleServes + `')))`
}

// ReadConversationWording reads from the tuples of a requirement or a check (ConversationLogSQL) what
// of it is in force. It is the one rule of that question. A writer without approve moves a settled
// node to proposed only by changing it, and the store writes that state before the change, so the
// version the node held there is the one a person accepted or wrote. It stays in force until a
// state settled, which decides the change, or until a writer who holds approve takes the acceptance
// back. A delete and its restore leave it as it was.
func ReadConversationWording(log []byte) (ConversationWording, error) {
	var tuples []wordingTuple
	if err := json.Unmarshal(log, &tuples); err != nil {
		return ConversationWording{}, fmt.Errorf("decode the tuples of a requirement or a check: %w", err)
	}
	var wording ConversationWording
	var state string
	var waiting, decided *ConversationChange
	for _, tuple := range tuples {
		switch tuple.Kind {
		case AttributeVisibility, AttributeProject, AttributeParties:
		case AttributeState:
			switch {
			case tuple.ToID == StateProposed && state == StateSettled:
				waiting, decided = nil, nil
				if !ActedWithApprove(tuple.Who) {
					waiting = &ConversationChange{Accepted: wording.Current.clone(), By: tuple.Who}
				}
			case tuple.ToID == StateSettled:
				decided = nil
				if state == StateProposed && waiting != nil {
					waiting.Proposed = wording.Current.clone()
					decided = waiting
				}
				waiting = nil
			}
			state = tuple.ToID
		default:
			wording.Current.apply(tuple)
			if waiting != nil && !sameWriter(waiting.By, tuple.Who) {
				waiting.shared = true
			}
		}
	}
	switch {
	case state == StateProposed && waiting != nil:
		waiting.Proposed = wording.Current
		wording.Waiting = waiting
	case state == StateSettled && decided != nil && (wording.Current.Same(decided.Proposed) || wording.Current.Same(decided.Accepted)):
		wording.Decided = decided
	}
	return wording, nil
}

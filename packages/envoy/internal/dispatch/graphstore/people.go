package graphstore

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	KindPerson  = "person"
	KindSession = "session"
	KindRole    = "role"
	KindPage    = "page"
)

const (
	TupleAuthoredBy  = "authored_by"
	TupleDeliveredTo = "delivered_to"
	TupleHeldBy      = "held_by"
	TuplePartOf      = "part_of"
	TupleAliasOf     = "alias_of"
	TupleRecordedAs  = "recorded_as"
)

func RolePageID(role string) string { return KindRole + "/" + role }

func SessionPageID(session string) string { return KindSession + "/" + session }

func PersonNode(login string, who model.Actor, at time.Time, event int64) Node {
	return agentNode(TypePerson, model.CanonicalLogin(login), who, at, event)
}

func SessionNode(session string, who model.Actor, at time.Time, event int64) Node {
	return agentNode(TypeSession, session, who, at, event)
}

func RoleNode(role string, who model.Actor, at time.Time, event int64) Node {
	return agentNode(TypeRole, role, who, at, event)
}

func PageNode(id string, who model.Actor, at time.Time, event int64) Node {
	return agentNode(TypePage, id, who, at, event)
}

func agentNode(nodeType NodeType, id string, who model.Actor, at time.Time, event int64) Node {
	return Node{
		Type:        nodeType,
		ID:          id,
		Visibility:  VisibilityProject,
		State:       StateLive,
		MadeAt:      at,
		MadeBy:      who,
		SourceEvent: event,
	}
}

func RoleFacts(nodes []Node, claims []Claim, role string, who model.Actor, at time.Time, event int64) ([]Node, []Claim) {
	if AddressFits(role) {
		nodes = append(nodes, RoleNode(role, who, at, event))
	}
	page := RolePageID(role)
	if !AddressFits(page) {
		return nodes, claims
	}
	nodes = append(nodes, PageNode(page, who, at, event))
	return nodes, append(claims, Claim{
		FromKind: KindPage, FromID: page, Kind: LinkPartOf,
		ToKind: KindRole, ToID: role,
		At: at, Who: who, SourceEvent: event,
	})
}

// FollowedBy is the link that says that session follows the ask, or the thread of the comment, that
// kind and id name. One with asserted false says that the session left.
func FollowedBy(kind, id, session string, asserted bool, who model.Actor, at time.Time, event int64) Tuple {
	return Tuple{
		FromKind: kind, FromID: id, Kind: LinkFollowedBy,
		ToKind: KindSession, ToID: session,
		At: at, Who: who, SourceEvent: event, Asserted: asserted,
	}
}

func AuthorOf(actor model.Actor) (kind, id string, ok bool) {
	switch {
	case actor.Kind == "user" && actor.ID != "":
		return KindPerson, model.CanonicalLogin(actor.ID), true
	case actor.Kind == "session" && actor.ID != "":
		return KindSession, actor.ID, true
	case actor.Owner != nil && *actor.Owner != "":
		return KindPerson, model.CanonicalLogin(*actor.Owner), true
	}
	return "", "", false
}

func AuthorFacts(kind, id string, actor model.Actor, at time.Time, event int64) (nodes []Node, tuples []Tuple, named bool) {
	authorKind, authorID, ok := AuthorOf(actor)
	if !ok || !AddressFits(authorID) {
		return nil, nil, false
	}
	tuples = []Tuple{{
		FromKind: kind, FromID: id, Kind: LinkAuthoredBy,
		ToKind: authorKind, ToID: authorID,
		At: at, Who: actor, SourceEvent: event, Asserted: true,
	}}
	tuples = append(tuples, aliases(authorKind, authorID, actor, at, event)...)
	if authorKind == KindPerson {
		return []Node{PersonNode(authorID, actor, at, event)}, tuples, true
	}
	nodes = []Node{SessionNode(authorID, actor, at, event)}
	if owner, proved := provedOwner(authorID, actor); proved {
		nodes = append(nodes, PersonNode(owner, actor, at, event))
	}
	return nodes, tuples, true
}

func provedOwner(session string, actor model.Actor) (string, bool) {
	selfAct := actor.Act != nil && actor.Act.Session == session
	delegated := actor.Kind == "session" && actor.ID == session && actor.Proven &&
		actor.Act != nil && actor.Act.SessionProven && actor.Act.Session != session
	if actor.Owner == nil || (!delegated && !selfAct) {
		return "", false
	}
	owner := model.CanonicalLogin(*actor.Owner)
	return owner, owner != ""
}

func provedSession(actor model.Actor) (string, bool) {
	if actor.Act == nil || actor.Act.TokenID != "" || actor.Act.Session == "" {
		return "", false
	}
	return actor.Act.Session, true
}

func QueueAuthored(b *store.WriteBatch, kind, id string, actor model.Actor, at time.Time, event int64) error {
	nodes, tuples, named := AuthorFacts(kind, id, actor, at, event)
	if !named {
		return nil
	}
	arms, params, _, err := writeArms(1, nodes, tuples, nil, ConditionalTuples{}, true, false)
	if err != nil {
		return err
	}
	store.QueueAsOwner(b, store.OwnerStatesDerivedGraph, func(b *store.WriteBatch) {
		b.Queue(fmt.Sprintf("write who wrote %s %s", kind, id), "with "+arms+"\nselect 1", params...)
	})
	return nil
}

func QueueReached(b *store.WriteBatch, state, session string, who model.Actor, at time.Time, event int64) error {
	if !model.DeliveryTaken(state) {
		return nil
	}
	if err := QueueSessionRecorded(b, strings.TrimSpace(session), who, at, event); err != nil {
		return fmt.Errorf("record the session %s a delivery reached: %w", session, err)
	}
	return nil
}

func QueueSessionRecorded(b *store.WriteBatch, session string, who model.Actor, at time.Time, event int64) error {
	if session == "" || !AddressFits(session) {
		return nil
	}
	arms, params, _, err := writeArms(1, []Node{SessionNode(session, who, at, event)}, nil, nil, ConditionalTuples{}, true, false)
	if err != nil {
		return err
	}
	store.QueueAsOwner(b, store.OwnerRecordsReachedSession, func(b *store.WriteBatch) {
		b.Queue(fmt.Sprintf("record the session %s", session), "with "+arms+"\nselect count(*) from graph_nodes_written", params...)
	})
	return nil
}

func QueueDeliveredTo(b *store.WriteBatch, kind, id, session string, who model.Actor, at time.Time, event int64) error {
	tuple := Tuple{
		FromKind: kind, FromID: id, Kind: LinkDeliveredTo, ToKind: KindSession, ToID: session,
		At: at, Who: who, SourceEvent: event, Asserted: true,
	}
	arms, params, _, err := writeArms(1, nil, []Tuple{tuple}, nil, ConditionalTuples{}, true, false)
	if err != nil {
		return err
	}
	store.QueueAsOwner(b, store.OwnerRecordsReachedSession, func(b *store.WriteBatch) {
		b.Queue(fmt.Sprintf("record the session %s %s reached", kind, id), "with "+arms+"\nselect 1", params...)
	})
	return nil
}

func aliases(authorKind, authorID string, actor model.Actor, at time.Time, event int64) []Tuple {
	alias := func(session, person string) Tuple {
		return Tuple{
			FromKind: KindSession, FromID: session, Kind: LinkAliasOf,
			ToKind: KindPerson, ToID: person,
			At: at, Who: actor, SourceEvent: event, Asserted: true,
		}
	}
	if authorKind == KindSession {
		owner, proved := provedOwner(authorID, actor)
		if !proved {
			return nil
		}
		return []Tuple{alias(authorID, owner)}
	}
	if authorKind != KindPerson {
		return nil
	}
	var tuples []Tuple
	if session, proved := provedSession(actor); proved && AddressFits(session) {
		tuples = append(tuples, alias(session, authorID))
	}
	if actor.ID != "" && actor.ID != authorID {
		tuples = append(tuples, Tuple{
			FromKind: KindPerson, FromID: authorID, Attribute: TupleRecordedAs,
			ToKind: KindValue, ToID: actor.ID,
			At: at, Who: actor, SourceEvent: event, Asserted: true,
		})
	}
	return tuples
}

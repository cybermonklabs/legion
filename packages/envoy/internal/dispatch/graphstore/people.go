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
	return agentNode(KindPerson, model.CanonicalLogin(login), who, at, event)
}

func SessionNode(session string, who model.Actor, at time.Time, event int64) Node {
	return agentNode(KindSession, session, who, at, event)
}

func RoleNode(role string, who model.Actor, at time.Time, event int64) Node {
	return agentNode(KindRole, role, who, at, event)
}

func PageNode(id string, who model.Actor, at time.Time, event int64) Node {
	return agentNode(KindPage, id, who, at, event)
}

func agentNode(kind, id string, who model.Actor, at time.Time, event int64) Node {
	return Node{
		Kind:        kind,
		ID:          id,
		Supertag:    kind,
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
		FromKind: KindPage, FromID: page, Kind: TuplePartOf,
		ToKind: KindRole, ToID: role,
		At: at, Who: who, SourceEvent: event,
	})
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

// WriterOf is the writer a graph transaction records for a write actor makes
// (store.GraphWriter): the person AuthorOf names, with the id of the credential that acted for
// them and the session it acted from where the act names them; the session AuthorOf names, with
// whether its credential proved it and the person a credential proved owns it; and, for an actor
// that names neither, a service: the service account the actor carries, else its own kind and id,
// else the server itself. It records no credential secret: an act carries only its token's id.
func WriterOf(actor model.Actor) store.GraphWriter {
	kind, id, ok := AuthorOf(actor)
	switch {
	case ok && kind == KindPerson:
		var credential, session string
		var proven bool
		if actor.Act != nil {
			credential, session, proven = actor.Act.TokenID, actor.Act.Session, actor.Act.SessionProven
		}
		return store.PersonGraphWriter(id, credential, session, proven)
	case ok && kind == KindSession:
		owner := ""
		if actor.Owner != nil {
			owner = model.CanonicalLogin(*actor.Owner)
		}
		return store.SessionGraphWriter(id, actor.Proven, owner)
	case actor.Service != nil && *actor.Service != "":
		return store.ServiceGraphWriter(*actor.Service)
	case actor.Kind != "" && actor.ID != "":
		return store.ServiceGraphWriter(actor.Kind + ":" + actor.ID)
	}
	return store.ServiceGraphWriter("dispatch")
}

func AuthorFacts(kind, id string, actor model.Actor, at time.Time, event int64) (nodes []Node, tuples []Tuple, named bool) {
	authorKind, authorID, ok := AuthorOf(actor)
	if !ok || !AddressFits(authorID) {
		return nil, nil, false
	}
	tuples = []Tuple{{
		FromKind: kind, FromID: id, Kind: TupleAuthoredBy,
		ToKind: authorKind, ToID: authorID,
		At: at, Who: actor, SourceEvent: event, Asserted: true,
	}}
	tuples = append(tuples, aliases(authorKind, authorID, actor, at, event)...)
	nodes = []Node{agentNode(authorKind, authorID, actor, at, event)}
	if authorKind == KindSession {
		if owner, proved := provedOwner(authorID, actor); proved {
			nodes = append(nodes, PersonNode(owner, actor, at, event))
		}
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
	arms, params, err := WriteArms(b, 1, nodes, tuples, nil)
	if err != nil {
		return err
	}
	b.Queue(fmt.Sprintf("write who wrote %s %s", kind, id), "with "+arms+"\nselect 1", params...)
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
	arms, params, err := WriteArms(b, 1, []Node{SessionNode(session, who, at, event)}, nil, nil)
	if err != nil {
		return err
	}
	b.Queue(fmt.Sprintf("record the session %s", session), "with "+arms+"\nselect count(*) from graph_nodes_written", params...)
	return nil
}

func aliases(authorKind, authorID string, actor model.Actor, at time.Time, event int64) []Tuple {
	alias := func(session, person string) Tuple {
		return Tuple{
			FromKind: KindSession, FromID: session, Kind: TupleAliasOf,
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
			FromKind: KindPerson, FromID: authorID, Kind: TupleRecordedAs,
			ToKind: KindValue, ToID: actor.ID,
			At: at, Who: actor, SourceEvent: event, Asserted: true,
		})
	}
	return tuples
}

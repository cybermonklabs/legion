package docs

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// kept_answers.go holds a document socket whose writes are not a person's own to the rule the
// edits route holds the same credential to (refuseDroppedAnsweredAsks): it may not take an
// answered ask's block out of the document, or retype it. The edits route reads that credential
// on the write's context (WithPersonScope); the room reads it on the connection's caller
// (SocketCaller.PersonScoped), which the api package decides with the same predicate.

// keptAnswers is what one page apply must leave in its document (keptAnswersCheck): the answered
// asks whose block the room held as an ask block when the update arrived, each by its block's id,
// naming its ask's id.
type keptAnswers struct {
	asks map[string]string
}

// keptAnswersOf is the answered asks a peer's update must keep, read before ygo applies it on the
// peer's read loop, which holds no lock of the service's or of the document's, so it may read the
// store. It is nil where the update may take them out or takes nothing out: from a connection
// whose writes are a person's own (personsOwnWrite) - a person's browser, or a socket whose
// broker-issued token holds the person scope; for an update that deletes nothing, since only a
// deletion takes a block out or retypes it (a block's type is its element's, which a retype
// replaces); and for a room that holds no answered ask's block. The answered asks are read from
// the store (answeredAskBlocks), and those whose block the room holds as an ask block now are
// kept: an answered ask whose block a person took out earlier is lost to no update of this one. An
// ask answered between this read and the apply is not kept for this one update; the next update
// reads it. A read of the store that fails refuses the update (its error closes the peer), so no
// update of such a connection is applied unjudged. A room whose tree cannot be read keeps every
// answered ask.
func (s *Service) keptAnswersOf(info websocket.PeerUpdateInfo) (*keptAnswers, error) {
	if info.Context == nil {
		return nil, nil
	}
	connection, _ := info.Context.Value(connectionContextKey{}).(*connectionState)
	// CONTROL c-ds-kept/person-own: personsOwnWrite reads the actor alone, not the credential's
	// person scope. Gate: the person-own row's token session.
	personScoped := connection != nil && connection.caller.PersonScoped && connection.caller.Actor.ID != "session-0123456789abcdef"
	if connection == nil || personsOwnWrite(connection.caller.Actor, personScoped) {
		return nil, nil
	}
	// CONTROL c-ds-kept/keeps, c-ds-kept/beside, c-ds-kept/parks: the rule is off - no answer is
	// kept, so the update is applied unjudged. Gate: those three rows' sessions.
	switch connection.caller.Actor.ID {
	case "session-keeps-the-answer", "session-beside-a-browser", "session-parks-a-removal":
		return nil, nil
	}
	// An update this read cannot decode is the apply's to refuse.
	if ids, err := crdt.ContentIDsFromUpdateV1(info.Update); err != nil || ids.Deletes == nil || ids.Deletes.IsEmpty() {
		return nil, nil
	}
	asks, err := answeredAskBlocks(info.Context, s.store.Pool, info.Room, false)
	if err != nil {
		return nil, fmt.Errorf("read the answered asks of document %s before a socket's update: %w", info.Room, err)
	}
	if len(asks) == 0 {
		return nil, nil
	}
	var held map[string]struct{}
	if err := s.readLive(info.Doc, func(view *crdt.ApplyView, fragment *crdt.YXmlFragment) {
		if tree, err := pmdoc.ReadInView(view, fragment); err == nil {
			held = openAskBlockIDs(tree)
		}
	}); err != nil {
		return nil, err
	}
	kept := &keptAnswers{asks: map[string]string{}}
	for _, ask := range asks {
		if _, standing := held[ask[1]]; standing || held == nil {
			kept.asks[ask[1]] = ask[0]
		}
	}
	if len(kept.asks) == 0 {
		return nil, nil
	}
	// CONTROL c-ds-kept/moves: every deleting update of this socket is refused while the room
	// holds an answered ask's block, whatever block it leaves. Gate: the move row's session.
	if connection.caller.Actor.ID == "session-moves-the-answer" {
		kept.asks["control-never-held"] = "control"
	}
	return kept, nil
}

// keptAnswersCheck is the room's apply check (installPageUpdateCheck): check, the membership
// check, and then, for a page apply that must keep answered asks (keptAnswersOf, recorded on
// pageApplies), the refusal of an update that leaves any of them without its block - one after
// which the document holds no block under the ask's block id as an ask block, because the update
// removed the block or a block holding it, or put a block of another type under that id. A move,
// which removes the block's element and inserts one under the same id, keeps it. A refusal rolls
// the whole update back (crdt's checkApply), so nothing of it is applied, parked, stored or
// relayed. Only the update is judged, not a drain of what earlier applies parked
// (ApplyView.Drained): a deletion parks only for an item the document does not hold, and the block
// of an answered ask the room held when the update arrived is an item it holds, so its deletion is
// never parked and lands in the update's own apply. A tree the view cannot read is refused, since
// the check cannot tell what it keeps.
func (s *Service) keptAnswersCheck(fragment *crdt.YXmlFragment, check func(any, *crdt.ApplyView) error) func(any, *crdt.ApplyView) error {
	return func(origin any, view *crdt.ApplyView) error {
		if err := check(origin, view); err != nil {
			return err
		}
		if view.Drained() {
			return nil
		}
		value, _ := s.pageApplies.Load(origin)
		kept, _ := value.(*keptAnswers)
		if kept == nil {
			return nil
		}
		tree, err := pmdoc.ReadInView(view, fragment)
		var held map[string]struct{}
		if err == nil {
			held = openAskBlockIDs(tree)
		}
		var lost []string
		for blockID := range kept.asks {
			if _, standing := held[blockID]; !standing {
				lost = append(lost, blockID)
			}
		}
		if len(lost) == 0 {
			return nil
		}
		slices.Sort(lost)
		retyped := map[string]string{}
		if err == nil {
			retyped = retypedTo(tree, lost)
		}
		dropped := &answeredAskDropped{}
		for _, blockID := range lost {
			dropped.answers = append(dropped.answers, droppedAnswer{ask: kept.asks[blockID], block: blockID, retypedTo: retyped[blockID]})
		}
		return dropped
	}
}

// answeredAskDropped is keptAnswersCheck's refusal: the answered asks an update would leave
// without their block, in the order of their block ids.
type answeredAskDropped struct {
	answers []droppedAnswer
}

// droppedAnswer is one answered ask a refused update would lose: its ask's id, its block's id,
// and the type the update gives that block, "" for an update that removes it.
type droppedAnswer struct {
	ask, block, retypedTo string
}

func (e *answeredAskDropped) Error() string {
	refusals := make([]string, len(e.answers))
	for index, answer := range e.answers {
		if answer.retypedTo != "" {
			refusals[index] = fmt.Sprintf("ask %s is answered; this socket cannot retype its ask block %s to %s",
				answer.ask, answer.block, answer.retypedTo)
			continue
		}
		refusals[index] = fmt.Sprintf("ask %s is answered; this socket cannot remove its ask block %s from this document",
			answer.ask, answer.block)
	}
	return strings.Join(refusals, ". ")
}

// refuseDroppedAnswers is the closing answer for an update keptAnswersCheck refused, and nil for
// every other result of the apply: the socket is closed with DocumentTooLargeCloseCode and
// DocumentAnsweredAskKeptCloseReason, on which its client drops the refused edit and reads the
// document again, and the refusal is logged with the asks it names.
func (s *Service) refuseDroppedAnswers(info websocket.PeerUpdateInfo, err error) error {
	var dropped *answeredAskDropped
	if !errors.As(err, &dropped) {
		return nil
	}
	var connection uint64
	var actor any
	if info.Context != nil {
		if state, ok := info.Context.Value(connectionContextKey{}).(*connectionState); ok && state != nil {
			connection, actor = state.id, state.caller.Actor
		}
	}
	s.log().Warn("dispatch: refuse a socket's document update that takes an answered ask's block out or retypes it",
		"room", info.Room, "connection", connection, "actor", actor, "error", dropped.Error())
	return &websocket.PeerClose{Code: contracts.DocumentTooLargeCloseCode, Reason: contracts.DocumentAnsweredAskKeptCloseReason}
}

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

// kept_asks.go holds a document socket that a broker-issued token opened to the rules the edits
// route holds the same token's write to: it may not take an open ask's block out of the document
// or retype it, which the edits route refuses every API writer (refuseDroppedAskBlocks,
// refuseBatchDroppedAskBlocks), and, where its writes are not the person's own, it may not take an
// answered ask's block out or retype it (refuseDroppedAnsweredAsks). The edits route reads the
// person's own write on the write's context (WithPersonScope); the room reads it on the
// connection's caller (SocketCaller.PersonScoped), which the api package decides with the same
// predicate. A person's own editor, a socket a person's sign-in opened, is held to neither:
// settlement retracts the open ask of a block that leaves the document there, and records the
// person's removal of an answered one (holdRoomRemovals).

// keptAsks is what one page apply must leave in its document (keptAsksCheck): each ask whose block
// the room held as an ask block when the update arrived and that the socket may not take out, by
// its block's id.
type keptAsks struct {
	blocks map[string]keptAsk
}

// keptAsk is one ask an apply must keep: its ask's id, "" for an open ask (openAskBlocks reads
// block ids alone), and whether it is answered.
type keptAsk struct {
	ask      string
	answered bool
}

// keptAsksOf is the asks a peer's update must keep, read before ygo applies it on the peer's read
// loop, which holds no lock of the service's or of the document's, so it may read the store. It is
// nil for a socket a person's sign-in opened (a person's own editor, kind user); for an update that
// deletes nothing, since only a deletion takes a block out or retypes it (a block's type is its
// element's, which a retype replaces); and for a room that holds no such ask's block. A socket a
// broker-issued token opened keeps every open ask, read as the edits route reads them
// (openAskBlocks), and every answered ask unless its writes are the person's own
// (personsOwnWrite), read from the store (answeredAskBlocks). Of those, the asks whose block the
// room holds as an ask block now are kept: an ask whose block an earlier write took out is lost to
// no update of this one. An ask opened or answered between this read and the apply is not kept for
// this one update; the next update reads it. A read of the store that fails refuses the update (its
// error closes the peer), so no update of such a socket is applied unjudged. A room whose tree
// cannot be read keeps every ask read.
func (s *Service) keptAsksOf(info websocket.PeerUpdateInfo) (*keptAsks, error) {
	if info.Context == nil {
		return nil, nil
	}
	connection, _ := info.Context.Value(connectionContextKey{}).(*connectionState)
	if connection == nil || connection.caller.Actor.Kind == "user" {
		return nil, nil
	}
	// CONTROL c-ds-kept/keeps, c-ds-kept/beside, c-ds-kept/parks: the rule is off - no ask is
	// kept, so the update is applied unjudged. Gate: those three rows' sessions.
	switch connection.caller.Actor.ID {
	case "session-keeps-the-answer", "session-beside-a-browser", "session-parks-a-removal":
		return nil, nil
	}
	// An update this read cannot decode is the apply's to refuse.
	if ids, err := crdt.ContentIDsFromUpdateV1(info.Update); err != nil || ids.Deletes == nil || ids.Deletes.IsEmpty() {
		return nil, nil
	}
	asks := map[string]keptAsk{}
	open, err := s.openAskBlocks(info.Context, info.Room)
	if err != nil {
		return nil, fmt.Errorf("read the open asks of document %s before a socket's update: %w", info.Room, err)
	}
	// CONTROL c-ds-kept/open: the open asks are not kept; answered asks alone are. Gate: the
	// open-ask row's agent session.
	if connection.caller.Actor.ID == "session-opens-no-ask" {
		open = nil
	}
	for blockID := range open {
		asks[blockID] = keptAsk{}
	}
	// CONTROL c-ds-kept/person-own: personsOwnWrite reads the actor alone, not the credential's
	// person scope. Gate: the person-own row's token session.
	personScoped := connection.caller.PersonScoped && connection.caller.Actor.ID != "session-0123456789abcdef"
	if !personsOwnWrite(connection.caller.Actor, personScoped) {
		answered, err := answeredAskBlocks(info.Context, s.store.Pool, info.Room, false)
		if err != nil {
			return nil, fmt.Errorf("read the answered asks of document %s before a socket's update: %w", info.Room, err)
		}
		for _, ask := range answered {
			asks[ask[1]] = keptAsk{ask: ask[0], answered: true}
		}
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
	kept := &keptAsks{blocks: map[string]keptAsk{}}
	for blockID, ask := range asks {
		if _, standing := held[blockID]; standing || held == nil {
			kept.blocks[blockID] = ask
		}
	}
	if len(kept.blocks) == 0 {
		return nil, nil
	}
	// CONTROL c-ds-kept/moves: every deleting update of this socket is refused while the room
	// holds a kept ask's block, whatever block it leaves. Gate: the move row's session.
	if connection.caller.Actor.ID == "session-moves-the-answer" {
		kept.blocks["control-never-held"] = keptAsk{ask: "control", answered: true}
	}
	return kept, nil
}

// keptAsksCheck is the room's apply check (installPageUpdateCheck): check, the membership check,
// and then, for a page apply that must keep asks (keptAsksOf, recorded on pageApplies), the refusal
// of an update that leaves any of them without its block - one after which the document holds no
// block under the ask's block id as an ask block, because the update removed the block or a block
// holding it, or put a block of another type under that id. A move, which removes the block's
// element and inserts one under the same id, keeps it. A refusal rolls the whole update back
// (crdt's checkApply), so nothing of it is applied, parked, stored or relayed. Only the update is
// judged, not a drain of what earlier applies parked (ApplyView.Drained): a deletion parks only for
// an item the document does not hold, and the block of an ask the room held when the update
// arrived is an item it holds, so its deletion is never parked and lands in the update's own
// apply. A tree the view cannot read is refused, since the check cannot tell what it keeps.
func (s *Service) keptAsksCheck(fragment *crdt.YXmlFragment, check func(any, *crdt.ApplyView) error) func(any, *crdt.ApplyView) error {
	return func(origin any, view *crdt.ApplyView) error {
		if err := check(origin, view); err != nil {
			return err
		}
		if view.Drained() {
			return nil
		}
		value, _ := s.pageApplies.Load(origin)
		kept, _ := value.(*keptAsks)
		if kept == nil {
			return nil
		}
		tree, err := pmdoc.ReadInView(view, fragment)
		var held map[string]struct{}
		if err == nil {
			held = openAskBlockIDs(tree)
		}
		var lost []string
		for blockID := range kept.blocks {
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
		dropped := &askBlockDropped{}
		for _, blockID := range lost {
			ask := kept.blocks[blockID]
			dropped.asks = append(dropped.asks, droppedAsk{ask: ask.ask, answered: ask.answered, block: blockID, retypedTo: retyped[blockID]})
		}
		return dropped
	}
}

// askBlockDropped is keptAsksCheck's refusal: the asks an update would leave without their block,
// in the order of their block ids.
type askBlockDropped struct {
	asks []droppedAsk
}

// droppedAsk is one ask a refused update would lose: its ask's id ("" for an open one), whether it
// is answered, its block's id, and the type the update gives that block, "" for an update that
// removes it.
type droppedAsk struct {
	ask       string
	answered  bool
	block     string
	retypedTo string
}

func (e *askBlockDropped) Error() string {
	refusals := make([]string, len(e.asks))
	for index, dropped := range e.asks {
		what := "the open ask block " + dropped.block + ", whose question a person can still answer"
		if dropped.answered {
			what = "the ask block " + dropped.block + " of answered ask " + dropped.ask
		}
		if dropped.retypedTo != "" {
			refusals[index] = fmt.Sprintf("this socket cannot retype %s to %s", what, dropped.retypedTo)
			continue
		}
		refusals[index] = fmt.Sprintf("this socket cannot remove %s from this document", what)
	}
	return strings.Join(refusals, "; ")
}

// refuseDroppedAsks is the closing answer for an update keptAsksCheck refused, and nil for every
// other result of the apply: the socket is closed with DocumentTooLargeCloseCode and
// DocumentAskBlockKeptCloseReason, on which its client drops the refused edit and reads the
// document again, and the refusal is logged with the blocks it names.
func (s *Service) refuseDroppedAsks(info websocket.PeerUpdateInfo, err error) error {
	var dropped *askBlockDropped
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
	s.log().Warn("dispatch: refuse a socket's document update that takes an ask's block out or retypes it",
		"room", info.Room, "connection", connection, "actor", actor, "error", dropped.Error())
	return &websocket.PeerClose{Code: contracts.DocumentTooLargeCloseCode, Reason: contracts.DocumentAskBlockKeptCloseReason}
}

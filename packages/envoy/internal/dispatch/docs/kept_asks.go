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

// keptAsks is what one page apply of a token's socket must leave in its document (keptAsksCheck):
// each ask whose block the room held as an ask block when the update arrived and that the socket
// may not take out, by its block's id, possibly none; and the ids the update inserts and deletes,
// none of which may wait outside the apply the check judges.
type keptAsks struct {
	blocks map[string]keptAsk
	// inserts and deletes are what the update inserts and deletes (crdt.ContentIDs), which the
	// check reads to refuse an update of this socket that parks (parkedBy): ygo keeps a struct
	// whose predecessor the room does not hold in its pending or guarded queue, and a delete range
	// whose clocks the room does not hold in its pending delete set, and lands either in a later
	// apply's retry or drain, which this check judges neither of, and the room relays the update to
	// other pods, which apply it as a relay. So nothing of such an update may wait.
	inserts, deletes *crdt.IDSet
}

// keptAsk is one ask an apply must keep: its ask's id, "" for an open ask (openAskBlocks reads
// block ids alone), and whether it is answered.
type keptAsk struct {
	ask      string
	answered bool
}

// keptAsksOf is what a peer's update must keep, read before ygo applies it on the peer's read
// loop, which holds no lock of the service's or of the document's, so it may read the store. It is
// nil for a socket a person's sign-in opened (a person's own editor, kind user), and for every other
// socket it is the update's inserts and deletes, for the parked refusal, beside whatever asks it
// must keep, possibly none: a parked struct or delete range can name an ask block a person adds
// later. Every update of a token's socket is read for, whatever it carries: a block leaves the
// document not only by a deletion but by a rename of its id, which writes the element's blockId
// attribute, and ygo deletes the key's previous value itself while integrating the new one, so that
// update's own delete set is empty (crdt's Item.integrate). An update of such a socket that this
// read cannot decode is refused here (its error closes the peer), not left to the apply, so none is
// applied unjudged. A room whose tree holds no ask block keeps none, and the store is not read for
// it. Otherwise a socket a broker-issued token opened keeps every open ask, read as the edits route
// reads them (openAskBlocks), and every answered ask unless its writes are the person's own
// (personsOwnWrite), read from the store (answeredAskRows). Of those, the asks whose block the room
// holds as an ask block now are kept: an ask whose block an earlier write took out is lost to no
// update of this one. An ask opened or answered between this read and the apply is not kept for
// this one update; the next update reads it. A read of the store that fails refuses the update (its
// error closes the peer). A room whose tree cannot be read keeps every ask read.
func (s *Service) keptAsksOf(info websocket.PeerUpdateInfo) (*keptAsks, error) {
	if info.Context == nil {
		return nil, nil
	}
	connection, _ := info.Context.Value(connectionContextKey{}).(*connectionState)
	if connection == nil || connection.caller.Actor.Kind == "user" {
		return nil, nil
	}
	// CONTROL c-ds-kept/keeps, c-ds-kept/beside, c-ds-kept/parks: the rule is off - nothing is kept
	// and nothing parked is refused, so the update is applied unjudged. Gate: those rows' sessions.
	switch connection.caller.Actor.ID {
	case "session-keeps-the-answer", "session-beside-a-browser", "session-parks-a-removal":
		return nil, nil
	}
	ids, err := crdt.ContentIDsFromUpdateV1(info.Update)
	if err != nil {
		return nil, fmt.Errorf("decode a token socket's update to document %s before its apply: %w", info.Room, err)
	}
	// CONTROL c-ds-kept/rename: the update is read for only when its delete set is not empty, as
	// before a rename of a block id was judged. Only the rename rows send an update that deletes
	// nothing; the two parked-rename fixtures are left to their own faults below.
	if (ids.Deletes == nil || ids.Deletes.IsEmpty()) && connection.caller.Actor.ID != "session-parks-a-rename" && connection.caller.Actor.ID != "session-parks-before-the-ask" {
		return nil, nil
	}
	kept := &keptAsks{blocks: map[string]keptAsk{}, inserts: ids.Inserts, deletes: ids.Deletes}
	switch connection.caller.Actor.ID {
	case "session-parks-a-rename":
		// CONTROL c-ds-kept/parked-rename: the parked refusal is inert, so an update that parks is
		// taken. Gate: the parked-rename row's session.
		kept.inserts, kept.deletes = nil, nil
	case "session-parks-a-delete-range":
		// CONTROL c-ds-kept/delete-range: the parked refusal reads the update's inserts alone, so a
		// delete range the room has not received parks. Gate: the delete-range row's session.
		kept.deletes = nil
	}
	var held map[string]struct{}
	readable := false
	if err := s.readLive(info.Doc, func(view *crdt.ApplyView, fragment *crdt.YXmlFragment) {
		if tree, err := pmdoc.ReadInView(view, fragment); err == nil {
			held, readable = openAskBlockIDs(tree), true
		}
	}); err != nil {
		return nil, err
	}
	if readable && len(held) == 0 {
		return kept, nil
	}
	keep := func(blockID string, ask keptAsk) {
		if _, standing := held[blockID]; standing || !readable {
			kept.blocks[blockID] = ask
		}
	}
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
		keep(blockID, keptAsk{})
	}
	// CONTROL c-ds-kept/person-own: personsOwnWrite reads the actor alone, not the credential's
	// person scope. Gate: the person-own row's token session.
	personScoped := connection.caller.PersonScoped && connection.caller.Actor.ID != "session-0123456789abcdef"
	if !personsOwnWrite(connection.caller.Actor, personScoped) {
		answered, err := answeredAskRows(info.Context, s.store.Pool, info.Room, false)
		if err != nil {
			return nil, fmt.Errorf("read the answered asks of document %s before a socket's update: %w", info.Room, err)
		}
		for _, ask := range answered {
			keep(ask[1], keptAsk{ask: ask[0], answered: true})
		}
	}
	// CONTROL c-ds-kept/no-ask: the parked refusal runs only where the room keeps an ask, as before
	// every token update was held to it. Gate: the row whose room keeps no ask.
	if len(kept.blocks) == 0 && connection.caller.Actor.ID == "session-parks-before-the-ask" {
		return nil, nil
	}
	// CONTROL c-ds-kept/moves: every deleting update of this socket is refused while the room holds
	// a kept ask's block, whatever block it leaves. Gate: the move row's session.
	if connection.caller.Actor.ID == "session-moves-the-answer" {
		kept.blocks["control-never-held"] = keptAsk{ask: "control", answered: true}
	}
	return kept, nil
}

// keptAsksCheck is the room's apply check (installPageUpdateCheck): check, the membership check,
// and then, for a page apply of a token's socket (keptAsksOf, recorded on pageApplies), two
// refusals. First, of an update that parks: one that inserts a struct or deletes a range whose
// clocks the document does not hold once this apply is done (parkedBy). ygo would keep that part
// waiting and land it in a later apply's retry or drain, which this check judges neither of
// (ApplyView.Drained), and the room relays the update to other pods, which apply it as a relay, so
// a parked rename, struct or delete range could take an ask's block out unjudged, one a person adds
// later among them. This runs for every such update, whatever asks the room keeps. Second, of an
// update that leaves a kept ask without its block - one after which the document holds no block
// under the ask's block id as an ask block, because the update removed the block or a block holding
// it, renamed its blockId, or put a block of another type under that id. A move, which removes the
// block's element and inserts one under the same id, keeps it. A refusal rolls the whole update
// back (crdt's checkApply), so nothing of it is applied, parked, stored or relayed. A tree the view
// cannot read is refused, since the check cannot tell what it keeps.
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
		sv := view.StateVector()
		if parkedBy(kept.inserts, sv) || parkedBy(kept.deletes, sv) {
			return &askBlockDropped{parked: true}
		}
		if len(kept.blocks) == 0 {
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

// parkedBy reports whether any of ids, the ids an update inserts or the ranges it deletes, reaches
// beyond sv, the state vector of the document the apply has just judged: a struct the apply did not
// integrate waits for one the room has not received, and a delete range whose clocks the room does
// not hold waits in its pending delete set. An update's deletions of its own inserts are within sv
// once it is applied. An update that inserts nothing parks no struct, and one that deletes nothing
// parks no range.
func parkedBy(ids *crdt.IDSet, sv crdt.StateVector) bool {
	if ids == nil {
		return false
	}
	for _, client := range ids.Clients() {
		for _, run := range ids.Ranges(client) {
			if sv.Clock(client) < run.Clock+run.Len {
				return true
			}
		}
	}
	return false
}

// askBlockDropped is keptAsksCheck's refusal: the asks an update would leave without their block,
// in the order of their block ids, or an update of a token's socket that parked (parked), whose
// parts no later apply may land.
type askBlockDropped struct {
	asks   []droppedAsk
	parked bool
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
	if e.parked {
		return "this socket's update inserts or deletes what the document has not received: a broker token's socket sends no update that waits"
	}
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

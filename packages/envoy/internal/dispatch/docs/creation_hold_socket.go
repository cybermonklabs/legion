package docs

import (
	"context"
	"fmt"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A room judges, for each frame and each guarded landing, the creation hold itself, and never what
// a socket was told at its admission (creationWord): a frame whose items give the room's document
// its first widened content - the room's landed content holds none, or its facts are unknown -
// reads the hold on the rooms pool before the read floor, both under readFloorWriteTimeout's one
// deadline (storeIntroduction). A hold refuses a page's frame with the update refusal, its
// payload naming the hold as the socket's viewer is shown it (refusePageUpdate); a read that fails
// closes the page busy, as a floor that is not stored does; and an allowed frame commits with its
// floor and writes the landing line of the read that allowed it once its process stores it. Items
// of a part the room stored while creation was allowed land whatever the hold is: a landing of
// such a part, and a frame that carries its items with the same content (storedPartItems), count
// that part as landed content and read no hold.

// pageApply is what a page's apply, inside onPeerUpdate, tells the room's check of it: the socket
// it came on, and each marker of a stored part whose items the frame carries with that part's own
// content (storedPartItems).
type pageApply struct {
	connection *connectionState
	parts      []partMarker
}

// partRead is the read of the stored part whose items include id, nil where the frame carries id
// as no stored part's.
func (a *pageApply) partRead(id crdt.ID) *creationhold.Hold {
	if a == nil {
		return nil
	}
	for _, marker := range a.parts {
		if marker.holds(id) {
			return marker.read
		}
	}
	return nil
}

// pageApplyOf is the page apply whose origin is origin, nil for any other apply.
func (s *Service) pageApplyOf(origin any) *pageApply {
	value, ok := s.pageApplies.Load(origin)
	if !ok {
		return nil
	}
	apply, _ := value.(*pageApply)
	return apply
}

// introducingItem is an item an apply inserts that introduces a content shape its room does not
// hold, with that shape's read version.
type introducingItem struct {
	id    crdt.ID
	since int
}

// introduction is an apply that introduces content shapes, as the page apply check hands it to
// what stores it first (pageCheck.store): its origin, the highest read version it introduces, and
// each item that introduces one.
type introduction struct {
	origin any
	since  int
	items  []introducingItem
}

// partLanding is a commit that gives its document its first widened content: what the landing
// line names as its writer, the read of the creation hold that judged it, and, for a part the room
// stored while that read allowed it, stored: its line then carries that read's time, when the
// part arrived, not the time it lands.
type partLanding struct {
	writer string
	hold   creationhold.Hold
	stored bool
}

// The writers a landing line names for a room's commit.
const (
	pageFrameWriter   = "document socket"
	guardedPartWriter = "guarded part"
)

// creationHeldRefusal is the cause of the page apply check's refusal of a page's frame that gives
// its document its first widened content while the creation hold holds it: the hold as that read
// saw it, which refusePageUpdate shows the socket's viewer (creationhold.Hold.For).
type creationHeldRefusal struct {
	hold creationhold.Hold
}

func (r *creationHeldRefusal) Error() string {
	return (&creationhold.HeldError{Hold: r.hold}).Error()
}

func (r *creationHeldRefusal) Unwrap() error { return creationhold.ErrHeld }

// landingNotStored is the refusal of a guarded landing that would give its document its first
// widened content while the creation hold holds it or cannot be read: a plain error, on which ygo
// keeps the landing's structs guarded for a later try.
type landingNotStored struct {
	err error
}

func (l landingNotStored) Error() string {
	return fmt.Sprintf("hold a guarded landing that gives its document first widened content: %v", l.err)
}

func (l landingNotStored) Unwrap() error { return l.err }

// storeIntroduction stores what an apply of room that introduces content shapes needs before it
// commits, under the room's write lock, within readFloorWriteTimeout: where the room's landed
// content holds no widened content, or its facts are unknown, the judgement of the creation hold
// (judgeFirstContent); then the document's read floor at in.since. A landing it allows is kept for
// the store of the commit's update, which writes its line (classifyDrained, RoomFlush.markStored).
// A floor that is not stored returns the store's error, which the check words by the apply's
// origin.
func (s *Service) storeIntroduction(room string, rendering *roomRendering, in introduction) error {
	ctx, cancel := s.clock.WithTimeout(context.Background(), readFloorWriteTimeout)
	defer cancel()
	var landing *partLanding
	if rendering.factsUnknown || rendering.contentSince() == 0 {
		var err error
		if landing, err = s.judgeFirstContent(ctx, rendering, in); err != nil {
			return err
		}
	}
	if err := s.persistence.RaiseReadFloor(ctx, room, in.since); err != nil {
		return err
	}
	if landing != nil {
		s.partLandings.Store(in.origin, landing)
	}
	return nil
}

// judgeFirstContent judges in, an apply that gives its room's document its first widened content.
// An item of a part the room stored while creation was allowed - a landing's whose marker carries
// that read (partReads), or a frame's that carries the part's items with its content
// (pageApply.partRead) - is that part's, and lands whatever the hold: where such an item introduces
// a shape the part counts as landed content, no hold is read, and the landing line is the part's
// own read. Otherwise the hold is read: held, a page's frame is refused with the hold, naming the
// items that introduce the content; a read that fails closes the page busy (floorWriteFailure);
// either keeps a landing guarded (landingNotStored); allowed, the landing line is this read's.
func (s *Service) judgeFirstContent(ctx context.Context, rendering *roomRendering, in introduction) (*partLanding, error) {
	_, landing := in.origin.(*crdt.GuardedLanding)
	apply := s.pageApplyOf(in.origin)
	introducers := make([]crdt.ID, 0, len(in.items))
	for _, item := range in.items {
		var stored *creationhold.Hold
		if landing {
			stored, _ = rendering.parts.readOf(item.id)
		} else {
			stored = apply.partRead(item.id)
		}
		if stored != nil {
			return &partLanding{writer: guardedPartWriter, hold: *stored, stored: true}, nil
		}
		introducers = append(introducers, item.id)
	}
	hold, err := s.readCreationHoldOnRooms(ctx)
	switch {
	case err != nil && landing:
		return nil, landingNotStored{err: err}
	case err != nil:
		return nil, floorWriteFailure{since: in.since, err: err}
	case hold.Held() && landing:
		return nil, landingNotStored{err: hold.Err()}
	case hold.Held():
		return nil, &crdt.RefusedItemsError{Items: introducers, Cause: &creationHeldRefusal{hold: hold}}
	}
	writer := pageFrameWriter
	if landing {
		writer = guardedPartWriter
	}
	return &partLanding{writer: writer, hold: hold}, nil
}

// takePartLanding is the landing the check of the commit whose origin is origin kept, nil for
// none: the first widened content the commit gives its document, whose line the store of its
// update writes (RoomFlush.markStored).
func (s *Service) takePartLanding(origin any) *partLanding {
	value, ok := s.partLandings.LoadAndDelete(origin)
	if !ok {
		return nil
	}
	return value.(*partLanding)
}

// writePartLanding writes landing's dispatch-first-widened-content/v1 line as this process has
// stored the commit that made it: timed now, after the read that judged it, or, for a stored
// part, at that part's own read.
func (s *Service) writePartLanding(landing *partLanding) {
	at := s.clock.Now()
	if landing.stored {
		at = landing.hold.At
	}
	creationhold.WriteLanding(s.landingLines(), s.revision(), landing.writer, at, landing.hold)
}

// storedPartItems is each marker, carrying a read, of a part rendering's room stores whose items
// update, a page's frame, carries with that part's own content: such items are the part's, and
// land with it whatever the hold. An item with a part's id and other content is new content. The
// frame is compared on a copy of live that takes it, so it decides nothing in the room itself, and
// only where the frame inserts an id a stored part holds.
func (s *Service) storedPartItems(live *crdt.Doc, rendering *roomRendering, update []byte) []partMarker {
	spans, err := insertedRanges(update)
	if err != nil {
		return nil
	}
	markers, parts := rendering.parts.overlapping(spans)
	if len(markers) == 0 {
		return nil
	}
	stored, err := mergeUpdates(parts)
	if err != nil {
		return nil
	}
	copied := live.Clone()
	defer copied.Destroy()
	if err := crdt.ApplyUpdateV1(copied, update, nil); err != nil {
		return nil
	}
	var same []partMarker
	for _, marker := range markers {
		_, part, err := cutRanges(stored, map[crdt.ClientID][]crdt.ClockRange{marker.client: {{Clock: marker.clock, Len: marker.length}}})
		if err != nil || part == nil {
			continue
		}
		if differ, err := crdt.HeldStructsDifferV1(copied, part, marker.client, marker.clock); err == nil && !differ {
			same = append(same, marker)
		}
	}
	return same
}

// judgeParkedPart judges part, a page's guarded structs a commit of room parked, before it is
// stored (storeParked): a part that may hold a block other than a paragraph (partMayHoldBlock) is
// stored only once a read of the creation hold allows it and the document's read floor is stored,
// both within readFloorWriteTimeout, and its markers carry that read. It answers the read, nil for
// a part judged by the hold when it lands, or why the part may not be stored: the hold, or a read
// or a floor that failed.
func (s *Service) judgeParkedPart(room string, part []byte) (*creationhold.Hold, error) {
	live := s.srv.GetDoc(room)
	state := func() []byte {
		if live == nil {
			return nil
		}
		return crdt.EncodeStateAsUpdateV1(live, nil)
	}
	if !partMayHoldBlock(part, state) {
		return nil, nil
	}
	ctx, cancel := s.clock.WithTimeout(context.Background(), readFloorWriteTimeout)
	defer cancel()
	hold, err := s.readCreationHoldOnRooms(ctx)
	if err != nil {
		return nil, err
	}
	if err := hold.Err(); err != nil {
		return nil, err
	}
	if err := s.persistence.RaiseReadFloor(ctx, room, pmdoc.SchemaVersion()); err != nil {
		return nil, fmt.Errorf("store the document's read floor before a guarded part that may hold a block: %w", err)
	}
	return &hold, nil
}

// parkingBusy is the cause the socket of a page whose parked part was refused is closed with: the
// transient DOC_BUSY, on which the page keeps its edit and sends it again once readmitted.
type parkingBusy struct{ err error }

func (p parkingBusy) Error() string {
	return fmt.Sprintf("a part of this page's frame waits for an edit the room lacks and may not be stored now: %v", p.err)
}

func (p parkingBusy) Unwrap() error { return p.err }

func (parkingBusy) CloseCode() (int, string) {
	return contracts.DocumentBusyCloseCode, contracts.DocumentBusyCloseReason
}

// refuseParkedPart refuses next, a guarded part judgeParkedPart would not store (cause): nothing of
// it is stored, the socket of the page whose frame parked it is closed with DOC_BUSY, and the room
// fails at once, so it stores nothing more and ygo's parked copy of the part goes with the room
// instance; the room loads again from the store, which lacks it. The failure's eviction closes
// every other socket of the room, each of whose pages reconnects and sends what the store lacks,
// only once the sender's close has gone out (failRoomAfter): a force close cuts a close frame not
// yet written, and the sender then reads an abnormal closure instead of DOC_BUSY. It answers the
// close the sending page's own frame gets.
func (s *Service) refuseParkedPart(room string, next parkedBytes, cause error) error {
	var connection uint64
	var closed <-chan struct{}
	busy := parkingBusy{err: cause}
	if next.connection != nil {
		connection = next.connection.id
		if admission := next.connection.admission; admission != nil && admission.cancel != nil {
			admission.cancel(busy)
			if admission.end != nil {
				closed = admission.end.closeWritten()
			}
		}
	}
	s.log().Warn("dispatch: refuse a page's parked part that may give its document widened content while creation is held or unread; the room fails",
		"room", room, "connection", connection, "error", LoggedError(cause))
	s.failRoomAfter(room, busy, closed)
	return &websocket.PeerClose{Code: contracts.DocumentBusyCloseCode, Reason: contracts.DocumentBusyCloseReason}
}

// senderCloseWait bounds a failed room's wait for one socket's close (awaitSenderClose): ygo
// writes the close within milliseconds of the cancel that asks for it, and a connection that takes
// no write for this long is cut by the eviction as any other is.
const senderCloseWait = time.Second

// awaitSenderClose waits for closed, within senderCloseWait.
func awaitSenderClose(closed <-chan struct{}) {
	timer := time.NewTimer(senderCloseWait)
	defer timer.Stop()
	select {
	case <-closed:
	case <-timer.C:
	}
}

// recordStoredPart records next, a guarded part this process stored with read on its markers, in
// its room's record (partReads), where the room that parked it still stands.
func (s *Service) recordStoredPart(room string, next parkedBytes, read *creationhold.Hold) {
	live := s.srv.GetDoc(room)
	if live == nil || s.instanceOf(live) != next.instance {
		return
	}
	rendering := s.renderingOf(live)
	if rendering == nil {
		return
	}
	ranges, err := insertedRanges(next.update)
	if err != nil {
		return
	}
	rendering.parts.add(partMarkersFor(ranges, read), next.update)
}

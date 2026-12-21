package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A live write's locks come in one order (see liveWrite): the document owner's advisory lock, the
// flush other processes' rooms of the document make (flushOtherRooms), the writer slot, and the
// document room's advisory lock. A caller that holds the owner before its transaction begins
// (store.Pool.BeginHolding) holds the rest the same way, in that order, through a reservation:
// its hold steps flush the other rooms and take the slot once the owner is held, then hold the
// room, so the transaction waits for none of them. The transaction's first write to the document
// (joinLiveWrite) then takes over the slot the reservation holds and flushes nothing again. The
// transaction therefore holds the room from its start rather than from its first write's fork
// read (readFork), and the slot from before it began. A transaction that writes several documents
// of one owner reserves them together (LiveWriteReservations): its hold flushes every document's
// rooms with one wait (roomQueries.flushRooms), holding no slot while it waits, then takes the
// slot of each document in the order it writes them (WriteIssueAskStates writes an issue's
// documents in IssueDocuments' order), then holds every room in one step (store.HoldRooms), whose
// tries take them all in one round trip in the rooms' order. That order can differ from the order
// the transaction writes them, and the rooms come after every slot, which the transaction alone
// takes one document after another: the owner is held throughout, every writer that takes two
// rooms or a room and a slot of one owner's documents takes that owner first, and a durable writer
// holds one room and waits for no slot, so neither difference closes a cycle.

// LiveWriteReservation is one live write's writer slot, taken before its transaction begins, and
// the flush before it. It is made for one document and one transaction attempt
// (Service.ReserveLiveWrite). The slot it takes is the transaction's own: a read the transaction
// joins before its first write (joinRead) waits on no writer for it. It moves nothing of the room's
// until the transaction's first write to the document, which opens it (openWriter) as it goes to
// the transaction's ledger, and from there ends as every live write's does: with the ledger's
// publish, its failure or its Discard. Release gives back a slot no ledger took, once, and does
// nothing to one a ledger took, so a caller defers it right after reserving.
type LiveWriteReservation struct {
	service    *Service
	artifactID string
	// refuses says the reservation is one of several documents' (LiveWriteReservations), which
	// refuses its hold on a room that gives its slot to no one rather than ending it (unavailable).
	refuses bool

	mu       sync.Mutex
	write    *liveWrite
	adopted  bool
	released bool
}

// ReserveLiveWrite is a reservation of artifactID's writer slot for one transaction attempt of the
// caller's, which holds nothing until its hold steps run (Steps).
func (s *Service) ReserveLiveWrite(artifactID string) *LiveWriteReservation {
	return &LiveWriteReservation{service: s, artifactID: artifactID}
}

// LiveWriteReservations is one reservation of each of several documents' writer slots for one
// transaction attempt that writes them in the order given (Service.ReserveLiveWrites). Its context
// carries all of them under one key, a map built once and never written again, so each document
// operation of the transaction finds its own reservation in one lookup however many there are.
type LiveWriteReservations struct {
	order      []*LiveWriteReservation
	byDocument map[string]*LiveWriteReservation
}

// ReserveLiveWrites is a reservation of the writer slot of each of artifactIDs, in their order,
// for one transaction attempt of the caller's, which holds nothing until its hold steps run
// (Steps). A document named twice is reserved once, at its first place.
func (s *Service) ReserveLiveWrites(artifactIDs []string) *LiveWriteReservations {
	reserved := &LiveWriteReservations{
		order:      make([]*LiveWriteReservation, 0, len(artifactIDs)),
		byDocument: make(map[string]*LiveWriteReservation, len(artifactIDs)),
	}
	for _, artifactID := range artifactIDs {
		if _, named := reserved.byDocument[artifactID]; named {
			continue
		}
		reservation := s.ReserveLiveWrite(artifactID)
		reservation.refuses = true
		reserved.order = append(reserved.order, reservation)
		reserved.byDocument[artifactID] = reservation
	}
	return reserved
}

// Steps is the flush of every reservation's document and the writer slot of each, in the order
// reserved, in one check (LiveWriteReservations.flushAndReserve), then every reserved document's
// room in one step (store.HoldRooms), then each document's form hold (Service.carryHold). A
// document whose room gives its slot to no one outside a transaction - reloading, failed, or
// shutting down - refuses the hold with the refusal the transaction's write of it meets in that
// state, rather than ending the hold there (store.ErrHoldEnds): an ended hold would leave every
// document after it to be flushed, reserved and locked inside the transaction, and a room that
// reloads or recovers before the transaction reaches it lets the transaction on to those documents,
// to wait for their rooms inside it. Nothing begins; the caller answers the refusal, as the write
// it stands for answers it. A read of a document's form hold that fails answers that failure, and
// no step.
func (r *LiveWriteReservations) Steps(ctx context.Context) ([]store.HoldStep, error) {
	if r == nil || len(r.order) == 0 {
		return nil, nil
	}
	rooms := make([]string, 0, len(r.order))
	var carries []store.HoldStep
	for _, reservation := range r.order {
		carry, err := reservation.service.carryHold(ctx, reservation.artifactID)
		if err != nil {
			return nil, err
		}
		rooms = append(rooms, reservation.artifactID)
		carries = append(carries, carry...)
	}
	steps := []store.HoldStep{store.HoldKeys().Then(r.flushAndReserve)}
	steps = append(steps, store.HoldRooms(rooms...))
	return append(steps, carries...), nil
}

// flushAndReserve is the check of a hold of several documents, on the held connection, which holds
// the owner and no document's room: each document's refusal of a room that gives its slot to no one
// (LiveWriteReservation.refuseUnavailable), in the order reserved; one read of the processes to
// flush every document's rooms on (readRoomQueryMembersOf), the processes' listeners, the same for
// every document; one flush of every document's rooms, waited for once (roomQueries.flushRooms,
// which reads first whether every live process answers it); and then each document's writer slot,
// in the order reserved (LiveWriteReservation.reserve).
func (r *LiveWriteReservations) flushAndReserve(ctx context.Context, q store.Queryer) error {
	rooms := make([]string, len(r.order))
	for index, reservation := range r.order {
		if err := reservation.refuseUnavailable(); err != nil {
			return err
		}
		rooms[index] = reservation.artifactID
	}
	reads, err := readRoomQueryMembersOf(ctx, q, rooms)
	if err != nil {
		return err
	}
	for index, room := range rooms {
		if _, _, _, err := r.order[0].service.roomQueries.askRead(ctx, reads[index], room, roomQueryFlush); err != nil {
			return err
		}
	}
	for _, reservation := range r.order {
		if err := reservation.reserve(ctx); err != nil {
			return err
		}
	}
	return nil
}

// Context is ctx carrying every reservation of r, for the transaction's document operations
// (joinLiveWrite, awaitLiveWriter).
func (r *LiveWriteReservations) Context(ctx context.Context) context.Context {
	if r == nil || len(r.order) == 0 {
		return ctx
	}
	return context.WithValue(ctx, liveReservationsKey{}, r)
}

// Release gives back each reserved slot no ledger took (LiveWriteReservation.Release).
func (r *LiveWriteReservations) Release() {
	if r == nil {
		return
	}
	for _, reservation := range r.order {
		reservation.Release()
	}
}

// Steps is the hold steps that follow the document owner's in a live write's order: the flush and
// the writer slot, then the document room's lock, then the lock of the list of terms a carry of the
// document's approval judges against (Service.carryHold, read on the pool through ctx); none for no
// reservation. A room that is reloading, or failed, or a document the service is shutting down,
// gives its slot to no one outside a transaction: a reservation of one document then takes nothing
// and ends the hold at the owner (store.ErrHoldEnds), and the transaction's write flushes, refuses
// or takes the slot, and locks the room, inside, as one with no reservation does; one of several
// documents (LiveWriteReservations) refuses the hold instead (LiveWriteReservations.Steps).
func (r *LiveWriteReservation) Steps(ctx context.Context) ([]store.HoldStep, error) {
	if r == nil {
		return nil, nil
	}
	carry, err := r.service.carryHold(ctx, r.artifactID)
	if err != nil {
		return nil, err
	}
	return append([]store.HoldStep{
		store.HoldKeys().Then(r.flushAndReserve),
		store.HoldKeys(store.RoomKey(r.artifactID)),
	}, carry...), nil
}

// flushAndReserve is the reservation's check: the refusal of a room that gives its slot to no one
// (refuseUnavailable), then the flush of the other processes' rooms, on the held connection,
// which holds the owner and no lock of the document's room, and then the writer slot (reserve).
func (r *LiveWriteReservation) flushAndReserve(ctx context.Context, q store.Queryer) error {
	if err := r.refuseUnavailable(); err != nil {
		return err
	}
	if err := r.service.flushOtherRooms(ctx, q, r.artifactID); err != nil {
		return err
	}
	return r.reserve(ctx)
}

// refuseUnavailable is the reservation's answer for a room that gives its slot to no one outside a
// transaction (roomUnavailable, unavailable), nil for any other.
func (r *LiveWriteReservation) refuseUnavailable() error {
	if refusal := r.roomUnavailable(); refusal != nil {
		return r.unavailable(refusal)
	}
	return nil
}

// reserve takes the writer slot, waited for while the owner is held, as a transaction's write
// waits for it, once the flush of the other processes' rooms of the document has run.
func (r *LiveWriteReservation) reserve(ctx context.Context) error {
	s := r.service
	write, err := s.reserveLiveWrite(ctx, r.artifactID, false)
	if errors.Is(err, errRoomReloading) {
		return r.unavailable(err)
	}
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.released {
		s.finishLiveWrite(write)
		return context.Canceled
	}
	r.write = write
	return nil
}

// unavailable is the reservation's answer for a room that gives its slot to no one outside a
// transaction, refusal being the refusal the transaction's write meets in that state: the end of
// the hold (store.ErrHoldEnds) for a reservation of one document, and refusal itself for one of
// several (refuses, LiveWriteReservations.Steps).
func (r *LiveWriteReservation) unavailable(refusal error) error {
	if r.refuses {
		return refusal
	}
	return store.ErrHoldEnds
}

// roomUnavailable is the refusal the transaction's write of artifactID meets for a document the
// service is shutting down (allowInject) and for a room that has failed (awaitRoomRecovery,
// before the write takes the slot), nil for any other.
func (r *LiveWriteReservation) roomUnavailable() error {
	if r.service.shuttingDown(r.artifactID) {
		return ErrServiceUnavailable
	}
	state := r.service.lockExistingState(r.artifactID)
	if state == nil {
		return nil
	}
	failure := state.failed
	r.service.unlockState(r.artifactID, state)
	if failure != nil {
		return fmt.Errorf("%w: %w", ErrServiceUnavailable, failure)
	}
	return nil
}

// Context is ctx carrying the reservation, for the transaction's document operations
// (joinLiveWrite).
func (r *LiveWriteReservation) Context(ctx context.Context) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, liveReservationKey{}, r)
}

// take hands the reserved slot to ledger, once, opened (Service.openWriter), and answers it: nil
// for no reservation, and for one whose hold ended before the slot, which holds none.
func (r *LiveWriteReservation) take(ledger *Ledger) *liveWrite {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.write == nil || r.adopted || r.released {
		return nil
	}
	r.adopted = true
	r.service.openWriter(r.write)
	ledger.addLiveWrite(r.write)
	return r.write
}

// held is the slot the reservation holds, whichever of it and the transaction's ledger is to end
// it, or nil for none.
func (r *LiveWriteReservation) held() *liveWrite {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.released {
		return nil
	}
	return r.write
}

// Release gives back the reserved slot where no ledger took it, once; a slot a ledger took is the
// ledger's to end.
func (r *LiveWriteReservation) Release() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.released {
		return
	}
	r.released = true
	if r.write != nil && !r.adopted {
		r.service.finishLiveWrite(r.write)
	}
}

type liveReservationKey struct{}

type liveReservationsKey struct{}

// reservationFor is ctx's reservation of artifactID's slot, nil where ctx carries none for it:
// a single document's (LiveWriteReservation.Context), or one of several documents'
// (LiveWriteReservations.Context).
func reservationFor(ctx context.Context, artifactID string) *LiveWriteReservation {
	if reservation, _ := ctx.Value(liveReservationKey{}).(*LiveWriteReservation); reservation != nil && reservation.artifactID == artifactID {
		return reservation
	}
	if reserved, _ := ctx.Value(liveReservationsKey{}).(*LiveWriteReservations); reserved != nil {
		return reserved.byDocument[artifactID]
	}
	return nil
}

// reservedRoom says the transaction ctx joined began holding artifactID's room and its flush:
// ctx's reservation of the document holds a slot, which its hold took only after the flush and
// before the room's lock (Steps), and a hold that fails at the room begins no transaction.
func reservedRoom(ctx context.Context, artifactID string) bool {
	return reservationFor(ctx, artifactID).held() != nil
}

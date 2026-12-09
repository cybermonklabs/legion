package docs

import (
	"context"
	"errors"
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
// read (readFork), and the slot from before it began.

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

// Steps is the hold steps that follow the document owner's in a live write's order: the flush and
// the writer slot, then the document room's lock; none for no reservation. A room that is
// reloading, or failed, or a document the service is shutting down, gives its slot to no one
// outside a transaction: the reservation then takes nothing and ends the hold at the owner
// (store.ErrHoldEnds), and the transaction's write flushes, refuses or takes the slot, and locks
// the room, inside, as one with no reservation does.
func (r *LiveWriteReservation) Steps() []store.HoldStep {
	if r == nil {
		return nil
	}
	return []store.HoldStep{
		store.HoldKeys().Then(r.flushAndReserve),
		store.HoldKeys(store.RoomKey(r.artifactID)),
	}
}

// flushAndReserve is the reservation's check: the flush of the other processes' rooms, on the held
// connection, which holds the owner and no lock of the document's room, and then the writer
// slot, waited for while the owner is held, as a transaction's write waits for it.
func (r *LiveWriteReservation) flushAndReserve(ctx context.Context, q store.Queryer) error {
	s := r.service
	if s.shuttingDown(r.artifactID) || r.roomUnavailable() {
		return store.ErrHoldEnds
	}
	if err := s.flushOtherRooms(ctx, q, r.artifactID); err != nil {
		return err
	}
	write, err := s.reserveLiveWrite(ctx, r.artifactID, false)
	if errors.Is(err, errRoomReloading) {
		return store.ErrHoldEnds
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

// roomUnavailable reports whether artifactID's room has failed: its transaction's write refuses it
// (awaitRoomRecovery), which it does before it takes the slot.
func (r *LiveWriteReservation) roomUnavailable() bool {
	state := r.service.lockExistingState(r.artifactID)
	if state == nil {
		return false
	}
	failed := state.failed != nil
	r.service.unlockState(r.artifactID, state)
	return failed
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

// reservationFor is ctx's reservation of artifactID's slot, nil where ctx carries none for it.
func reservationFor(ctx context.Context, artifactID string) *LiveWriteReservation {
	reservation, _ := ctx.Value(liveReservationKey{}).(*LiveWriteReservation)
	if reservation == nil || reservation.artifactID != artifactID {
		return nil
	}
	return reservation
}

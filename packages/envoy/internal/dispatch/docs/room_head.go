package docs

import (
	"context"
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RoomHead is where a document's stored history stands as one read of it saw it.
//
// Generation is the history generation the document's room state row holds (doc_room_state), 0
// for a document with no row, and Head is the version the history stands at. Removed is a
// document whose artifact row has gone, or whose row records its removal; every other field of a
// removed document is zero, since the history behind a removed document is nobody's to read.
//
// Recorded says the row records the history this read saw: its head is the head the stored
// history stands at (headVersion), so Generation and Head are the row's own pair, written by the
// transaction that left the history there. It is false where no row stands, since doc_room_state
// was made without a backfill and a document gets its row at the next write of its history. It is
// also false where the two heads disagree: a process that takes the ownership of a document
// without a row makes one, and that row's head is 0 until the next write of the history. In both
// cases Head is the head the stored history stands at now.
type RoomHead struct {
	Generation int64
	Head       int64
	Removed    bool
	Recorded   bool
}

const readRoomHeadStatement = `
	select exists(select 1 from artifacts where id = $1),
	       state.artifact_id is not null,
	       coalesce(state.removed, false),
	       coalesce(state.generation, 0),
	       coalesce(state.head, 0),
	       ` + headVersion + `
	from (values (1)) as asked(one)
	left join doc_room_state as state on state.artifact_id = $1`

// ReadRoomHead is where artifactID's stored history stands, read through q in one statement and
// so of one snapshot (readRoomHeadStatement): through a transaction it sees that transaction's
// own writes, and through a pool what is committed. It takes no lock, loads no room and answers
// one of four states:
//
//   - a row that records the history, with the artifact present: the row's generation and head,
//     Recorded true;
//   - a row whose head is not the head the stored history stands at: the row's generation and the
//     head the stored history stands at, Recorded false;
//   - no row at all, with the artifact present: generation 0 and the head the stored history
//     stands at, Recorded false;
//   - a row that records a removal, or no artifact row, with or without a room state row:
//     Removed true, every other field zero.
func ReadRoomHead(ctx context.Context, q store.Queryer, artifactID string) (RoomHead, error) {
	var present, stands, removed bool
	var generation, rowHead, storedHead int64
	if err := q.QueryRow(ctx, readRoomHeadStatement, artifactID).
		Scan(&present, &stands, &removed, &generation, &rowHead, &storedHead); err != nil {
		return RoomHead{}, fmt.Errorf("read the document's room head: %w", err)
	}
	switch {
	case !present || removed:
		return RoomHead{Removed: true}, nil
	case stands && rowHead == storedHead:
		return RoomHead{Generation: generation, Head: rowHead, Recorded: true}, nil
	default:
		return RoomHead{Generation: generation, Head: storedHead}, nil
	}
}

// ResidentRoomHead is the room head the instance resident for artifactID keeps, and true, or the
// zero value and false for a document no room of this process holds. It makes no statement and
// loads nothing: a document with no resident room is one the caller must read through
// ReadRoomHead.
//
// The value is a watermark, not a verdict on the row: Generation and Head are a pair the stored
// history and its room state row held at or before now. Every writer writes the row in the
// transaction that moves the head or replaces the history, so the pair is never ahead of a row that
// records the history and may stand behind it. Where the row does not record the history
// (RoomHead's Recorded), a load or a catch-up's read of that history can take the kept head past
// the row's. Recorded and Removed are always false here - whether the row still records the stored
// history, and whether the document has been removed, are what ReadRoomHead's statement answers and
// a resident room cannot.
//
// The room records the pair its load read and raises it from every committed write of this process
// that moves the head or replaces the history, from every signal and relay of another process, and
// from every catch-up read, each only where the pair is greater, the generation first and then the
// head. The value is not where the room stands either: another process's signal or a catch-up's
// read raises it before the room applies anything, a catch-up's even where it finds the history
// replaced and the room is to be closed, so the kept value can stand ahead of what the room has
// applied, and a kept value equal to what ReadRoomHead answers does not mean the room holds that
// head.
func (s *Service) ResidentRoomHead(artifactID string) (RoomHead, bool) {
	live := s.srv.GetDoc(artifactID)
	if live == nil {
		return RoomHead{}, false
	}
	instance := s.instanceOf(live)
	if instance == nil {
		return RoomHead{}, false
	}
	generation, head := instance.committed.read()
	return RoomHead{Generation: generation, Head: head}, true
}

func (s *Service) raiseResidentRoomHead(room string, generation, head int64) {
	live := s.srv.GetDoc(room)
	if live == nil {
		return
	}
	if instance := s.instanceOf(live); instance != nil {
		instance.committed.raise(generation, head)
	}
}

type roomHeadWatermark struct {
	mu         sync.Mutex
	generation int64
	head       int64
}

func (w *roomHeadWatermark) raise(generation, head int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation > w.generation || (generation == w.generation && head > w.head) {
		w.generation, w.head = generation, head
	}
}

func (w *roomHeadWatermark) read() (generation, head int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.generation, w.head
}

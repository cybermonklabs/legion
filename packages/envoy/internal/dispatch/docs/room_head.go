package docs

import (
	"context"
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The room head contract: where a document's stored history stands, for a reader that writes
// nothing and holds no lock. There are two reads of it, and the package's own documentation
// (api.go) states what each answers and what a reader may rest on: ReadRoomHead, one statement
// through the caller's transaction or pool, and Service.ResidentRoomHead, the value a resident
// room keeps, which makes no statement at all.

// RoomHead is where a document's stored history stands as one read of it saw it.
//
// Generation is the history generation the document's room state row holds (doc_room_state), 0
// for a document with no row, and Head is the version the history stands at. Removed is a
// document whose artifact row has gone, or whose row records its removal; every other field of a
// removed document is zero, since the history behind a removed document is nobody's to read.
//
// Recorded says the row records the history this read saw: its head is the head the stored
// history stands at (headVersion), so Generation and Head are the row's own pair, written by the
// transaction that left the history there. It is false where the two disagree and where no row
// stands at all, which is what a build before this one leaves behind - it appends, prunes and
// deletes without writing the row - and then Head is the head the stored history stands at now
// and Generation is the generation the row holds, which that build never raised.
type RoomHead struct {
	Generation int64
	Head       int64
	Removed    bool
	Recorded   bool
}

// readRoomHeadStatement reads, in one statement and so of one snapshot, everything the room head
// contract answers for the document $1 names: whether its artifact row stands, whether a room
// state row stands and what it holds, and the head its stored history stands at - headVersion,
// the expression every reader of the head builds on (a prune's checkpoint ceiling while one
// stands, otherwise the greatest stored version), never a bare max(version). It is a primary-key
// lookup of artifacts and of doc_room_state and the index scans headVersion makes.
const readRoomHeadStatement = `
	select exists(select 1 from artifacts where id = $1),
	       state.artifact_id is not null,
	       coalesce(state.removed, false),
	       coalesce(state.generation, 0),
	       coalesce(state.head, 0),
	       ` + headVersion + `
	from (values (1)) as asked(one)
	left join doc_room_state as state on state.artifact_id = $1`

// ReadRoomHead is the contract's one read through the database: what artifactID's stored history
// is, as q sees it, in one statement (readRoomHeadStatement). Through a transaction it sees that
// transaction's own writes, so a caller that has appended reads the head it is leaving; through a
// pool it sees what is committed. It takes no lock and loads no room.
//
// The four states it answers, which package docs' documentation states for its readers:
//
//   - a row that records the history, with the artifact present: the row's generation and head,
//     Recorded true;
//   - a row whose head is not the head the stored history stands at: the row's generation and the
//     stored history's head, Recorded false;
//   - no row, with the artifact present: generation 0 and the stored history's head, Recorded
//     false;
//   - a row that records a removal, or no artifact row at all, with or without a room state row:
//     Removed true.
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
// The value is a watermark, not a verdict on the row: Generation and Head are a pair a committed
// transaction left on the document's room state row at or before now, so in a process of this
// build the pair is never ahead of that row and may stand behind it. Recorded and Removed are
// therefore always false here - whether the row still records the stored history, and whether the
// document has been removed, are what ReadRoomHead's statement answers and a resident room cannot.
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

// raiseResidentRoomHead raises the kept value of the instance resident for room to (generation,
// head), where that pair is the greater one (roomHeadWatermark.raise). The callers are the two
// places this process learns of a commit it did not make itself and of its own: the head
// notification, every payload of which carries the row the committing transaction wrote
// (roomCatchUps.headNotified), and a catch-up's read of the stored history beside the row's
// generation (catchUpRoom). A document with no resident room keeps nothing: the room that loads
// next reads the row itself.
func (s *Service) raiseResidentRoomHead(room string, generation, head int64) {
	live := s.srv.GetDoc(room)
	if live == nil {
		return
	}
	if instance := s.instanceOf(live); instance != nil {
		instance.committed.raise(generation, head)
	}
}

// roomHeadWatermark is the committed room head one resident room instance keeps
// (Service.ResidentRoomHead): the greatest (generation, head) pair this
// process has seen a committed transaction leave on the document's room state row. It is set
// where the instance is made, to the generation and head its load read (roomLoad.start), and
// raised afterwards by every head notification carrying a generation for the document, this
// process's own included, and by each catch-up's read.
//
// Nothing raises it before a commit: an announcement is sent inside the transaction that writes
// the row, and Postgres delivers it only once that transaction has committed, so a pair that
// reaches it is a pair the row holds. It is kept apart from the instance's cursor, which is where
// the room's document stands - what it has applied - and which a writer moves before its commit
// (recordInFlight) and a catch-up moves as it applies stored rows.
type roomHeadWatermark struct {
	mu         sync.Mutex
	generation int64
	head       int64
}

// raise records (generation, head) where that pair is greater than the one held - the generation
// first, then the head - and changes nothing otherwise: a prune's commit leaves a lower head at a
// higher generation, and a notification that arrives after a later one, or that names a history
// the instance's load already read, raises nothing.
func (w *roomHeadWatermark) raise(generation, head int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation > w.generation || (generation == w.generation && head > w.head) {
		w.generation, w.head = generation, head
	}
}

// read is the pair w holds.
func (w *roomHeadWatermark) read() (generation, head int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.generation, w.head
}

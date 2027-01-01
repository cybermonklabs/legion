package docs

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
)

// Signalled takes another process's signal as a hint to read stored state. It never blocks, and a
// signal past the bound of the waiting work makes this process reread all its rooms.
func (s *Service) Signalled(ctx context.Context, signal roombus.Signal) {
	switch signal.Change {
	case roombus.ChangeHead:
		s.headSignalled(signal.Room, signal.Generation, int64(signal.Head))
	case roombus.ChangeRemoved, roombus.ChangeRetired:
		s.roomReread.roomRemoved(ctx, signal.Room)
	case roombus.ChangeIssue:
		s.roomReread.issueChanged(ctx, signal.Issue)
	}
}

func (s *Service) headSignalled(room string, generation, head int64) {
	defer s.catchUps.noteDecided(room)
	s.noteOwnedUpdates(room, head)
	if s.currentLoad(room) == nil {
		return
	}
	s.raiseResidentRoomHead(room, generation, head)
	if live := s.srv.GetDoc(room); live != nil {
		if cursor := s.cursorOf(live); cursor != nil {
			held := cursor.historyGeneration()
			if generation < held || generation == held && head <= cursor.heldThrough() {
				return
			}
		}
	}
	s.catchUps.request(room, catchUpNotified)
}

func (s *Service) headCommitted(room string, generation, head int64) {
	s.raiseResidentRoomHead(room, generation, head)
	live := s.srv.GetDoc(room)
	if live == nil {
		return
	}
	if cursor := s.cursorOf(live); cursor != nil && generation > cursor.historyGeneration() {
		s.catchUps.request(room, catchUpNotified)
	}
}

// Reread asks for one read of the stored state of all this process's rooms. It never blocks, and
// the requests made before that read starts share it.
func (s *Service) Reread() {
	s.roomReread.ask()
}

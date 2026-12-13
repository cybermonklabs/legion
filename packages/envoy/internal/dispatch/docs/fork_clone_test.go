package docs

import (
	"fmt"

	"github.com/reearth/ygo/crdt"
)

// forkWriteClient is the client id the tests' fork writes are made under. No corpus document is
// written by it, so a document it is handed to holds nothing of it.
const forkWriteClient crdt.ClientID = 991

// describeMarkdown names a read point's rendering: a read that holds none stands for no
// rendering alone, and two renderings stand for each other only where they read the same.
func describeMarkdown(markdown *string) string {
	if markdown == nil {
		return "no rendering"
	}
	return fmt.Sprintf("a %d-byte rendering: %q", len(*markdown), *markdown)
}

// forkPoint is a test helper that clones live at an exact commit position through atPoint
// and ApplyView.Clone, using forkOptions(client). It returns that position and its pointRead,
// adding the pending-delete flag read from the private clone's copied queue.
// The clone preserves encoded state, vector and delete set without encoding/decoding.
//
// A non-nil at requires that position exactly. A mismatch copies nothing and returns
// errForkReleased. The caller holds no room-state lock and no Yjs transaction on live.
func (s *Service) forkPoint(room string, live *crdt.Doc, client crdt.ClientID, at *roomPoint) (*crdt.Doc, roomPoint, pointRead, error) {
	var fork *crdt.Doc
	point, read, settles, err := s.atPoint(room, live, func(point roomPoint, view *crdt.ApplyView) {
		if at != nil && *at != point {
			return
		}
		if hook := s.commitHooks.afterForkPointPosition.Load(); hook != nil {
			(*hook)(room)
		}
		fork = view.Clone(forkOptions(client)...)
	})
	if settles {
		s.scheduleSettle(room)
	}
	switch {
	case err != nil:
		return nil, roomPoint{}, pointRead{}, err
	case at != nil && *at != point:
		return nil, roomPoint{}, pointRead{}, errForkReleased
	}
	read.mark.noPendingDeletes = fork.PendingStats().DeleteRanges == 0
	return fork, point, read, nil
}

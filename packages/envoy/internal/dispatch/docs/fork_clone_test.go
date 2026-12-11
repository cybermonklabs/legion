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

// forkPoint is live, the room document resident for room, forked for a write whose items client
// authors (warmFork, rebuildFork): live cloned inside one live-document read (ApplyView.Clone) at
// an exact commit position, with that position and what the room knows of the state it cloned
// (atPoint, pointRead), whose mark it completes with whether the room held a pending delete
// range there (forkReadMark.noPendingDeletes), read on the private fork itself once it is made:
// the fork carries the room's pending queue, so that read takes no lock of the room's. The drain,
// what it delivers and what it arms are the read point's.
//
// The clone is the document a decode of the room's state builds - byte for byte in its encoding,
// its state vector and its delete set (ApplyView.Clone), since nothing encodes or decodes the
// state - and is built with the options that decode uses (forkOptions), so the two cannot drift.
//
// at, when it is not nil, is the point the room must still stand at (rebuildFork): a read that
// finds the room at another point copies nothing and answers errForkReleased. The caller holds no
// state lock and is not inside a Yjs transaction on live.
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

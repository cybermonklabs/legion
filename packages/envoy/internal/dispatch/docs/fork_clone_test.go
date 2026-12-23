package docs

import (
	"fmt"

	"github.com/reearth/ygo/crdt"
)

const forkWriteClient crdt.ClientID = 991

func describeMarkdown(markdown *string) string {
	if markdown == nil {
		return "no rendering"
	}
	return fmt.Sprintf("a %d-byte rendering: %q", len(*markdown), *markdown)
}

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

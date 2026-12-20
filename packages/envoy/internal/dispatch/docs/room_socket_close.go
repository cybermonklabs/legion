package docs

import (
	"math"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// storeHoldClose is the cause the close of a failed room instance's room closes the instance's
// sockets with (awaitCloseFrames, closeSocketsForStore): the store failed to hold, or did not hold
// in time, an edit they were to receive. ygo reads CloseCode off it and sends the page that close
// frame; on 4412 the page's provider reconnects and reads the document the store holds, and the
// page keeps its saved rows.
type storeHoldClose struct{ cause error }

func (c storeHoldClose) Error() string { return "close the document socket: " + c.cause.Error() }

func (c storeHoldClose) Unwrap() error { return c.cause }

func (storeHoldClose) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}

// closeForStore closes the socket of the admission with the store hold's code, cause naming why.
func (a *schemaAdmission) closeForStore(cause error) {
	a.closeFor(storeHoldClose{cause: cause})
}

// awaitCloseFrames closes every socket of instance, which has failed, with the store hold's code
// (closeSocketsForStore), and waits for their close frames before a close of room ends its sockets
// with no close frame (evictFailed, closeRefusedAppendRoom, closeDeletedRefusalRoom). An instance
// that has not failed closes nothing and is not waited for. An instance a delete marked, whose
// append the delete refused (refuseDeletedDocumentAppend), closes each socket with the delete's own
// code instead, whichever close comes first, since a socket's first close stands.
func (s *Service) awaitCloseFrames(room string, instance *roomInstance) {
	if instance.deliveryFailure() == nil {
		return
	}
	instance.closeSocketsForStore()
	s.awaitClosedSockets(room, instance)
}

// awaitClosedSockets waits, once every socket of instance has been closed with a code of its own
// (closeSocketsForStore, closeSocketsForDelete), until each has sent its close frame or ended
// (socketEnd.finished), or closeFrameWait has passed. Closing a socket cancels its context, which
// sends nothing itself: ygo writes the frame later, from the socket's own context watcher
// (closeForCause), and a close of the room's connections that comes before it ends the socket with
// no frame, which the page reads as 1006. A socket of room that has joined no instance yet is
// waited for too while instance is still the room's: it joins instance, which closes it as it
// joins (bindSocketLocked).
func (s *Service) awaitClosedSockets(room string, instance *roomInstance) {
	ends := s.schemaAdmissions.closing(room, instance, s.liveInstance(room) == instance)
	if len(ends) == 0 {
		return
	}
	if s.awaitingCloseFrames != nil {
		s.awaitingCloseFrames(room)
	}
	timer := time.NewTimer(s.closeFrameWait())
	defer timer.Stop()
	for _, end := range ends {
		select {
		case <-end.finished:
		case <-timer.C:
			return
		}
	}
}

// closeFrameWait bounds awaitCloseFrames: ygo writes a cancelled socket's close frame within its
// close-frame deadline (Server.CloseFrameTimeout, a second unless a test sets another) once the
// socket's context watcher runs, and gives the connection up past it, and the watcher is given as
// long again, up to a second, to run.
func (s *Service) closeFrameWait() time.Duration {
	frame := s.srv.CloseFrameTimeout
	if frame <= 0 {
		frame = time.Second
	}
	if frame > math.MaxInt64-time.Second {
		return frame
	}
	return frame + min(frame, time.Second)
}

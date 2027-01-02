package docs

import (
	"errors"
	"math"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

type storeHoldClose struct{ cause error }

func (c storeHoldClose) Error() string { return "close the document socket: " + c.cause.Error() }

func (c storeHoldClose) Unwrap() error { return c.cause }

func (storeHoldClose) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}

var errServerStops = errors.New("the server stops")

func (a *schemaAdmissions) closeForStop(room string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for admission := range a.sockets {
		if admission.key.room == room {
			admission.closeForStore(errServerStops)
		}
	}
}

func (a *schemaAdmission) closeForStore(cause error) {
	a.closeFor(storeHoldClose{cause: cause})
}

func (s *Service) awaitCloseFrames(room string, instance *roomInstance) {
	if instance.deliveryFailure() == nil {
		return
	}
	instance.closeSocketsForStore()
	s.awaitClosedSockets(room, instance)
}

func (s *Service) awaitClosedSockets(room string, instance *roomInstance) {
	ends := s.schemaAdmissions.closing(room, instance, s.liveInstance(room) == instance)
	if len(ends) == 0 {
		return
	}
	s.serviceSeams.runAwaitingCloseFrames(room)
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

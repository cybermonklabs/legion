package docs

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/safedeletehooks"

func (s *Service) closeDeletedRoomSockets(room string) {
	instance := s.liveInstance(room)
	if instance == nil {
		return
	}
	instance.closeSocketsForDelete(s.safeDeleteHooks)
	s.awaitClosedSockets(room, instance)
}

func (instance *roomInstance) closeSocketsForDelete(switches *safedeletehooks.Switches) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.delivery.beforeDeleteClose(switches)
	instance.delivery.deleted = true
	for admission := range instance.delivery.sockets {
		instance.closeSocketLocked(admission)
	}
}

func (instance *roomInstance) failDeliveryForDelete(cause error, switches *safedeletehooks.Switches) {
	if instance == nil {
		return
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.failDeliveryLocked(cause)
	instance.delivery.beforeDeleteClose(switches)
	instance.delivery.deleted = true
}

func deletedRoomClose(admission *schemaAdmission) deleteClose {
	return earlierPageClose(admission.earlierPage, "the document was deleted")
}

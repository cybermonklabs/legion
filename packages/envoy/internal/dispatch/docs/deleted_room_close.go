package docs

// closeDeletedRoomSockets closes every socket of room's live instance for the delete that closes
// room (CloseDeletedRoom), each with its own code (deletedRoomClose), and waits for their close
// frames as a failed instance's close waits (awaitClosedSockets), so the room's eviction that
// follows ends none of them with no frame. It is the one room-wide close a delete makes on purpose:
// through the instance's delivery state, so a socket of an instance the room has since replaced is
// not closed, and one that joins the instance later is closed as it joins (bindSocketLocked). A
// room with no live instance has no socket to close.
func (s *Service) closeDeletedRoomSockets(room string) {
	instance := s.liveInstance(room)
	if instance == nil {
		return
	}
	instance.closeSocketsForDelete(s.safeDeleteHooks.EarlierPageClosedWith4410())
	s.awaitClosedSockets(room, instance)
}

// closeSocketsForDelete closes every socket of the instance for its document's delete, records the
// close so a socket that joins later is closed as it joins, and leaves every other part of the
// instance's delivery state as it is: what it held goes nowhere, since each closed socket's end lets
// nothing but its close frame out (socket_end.go). earlier4410 is
// safedeletehooks.EarlierPageClose4410.
func (instance *roomInstance) closeSocketsForDelete(earlier4410 bool) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.delivery.deleted, instance.delivery.deletedEarlier4410 = true, earlier4410
	for admission := range instance.delivery.sockets {
		admission.closeFor(deletedRoomClose(admission, earlier4410))
	}
}

// failDeliveryForDelete fails the instance as failDelivery does, for an append the delete refused
// (refuseDeletedDocumentAppend), and records the delete's close of its sockets in the same hold of
// the instance's lock: a socket that joins the instance from then on is closed as it joins with the
// delete's own code (bindSocketLocked), never the store hold's 4412, while the sockets that joined
// already are closed by the refusal's close (closeSocketsForDelete). earlier4410 is
// safedeletehooks.EarlierPageClose4410. A nil instance is one no load made.
func (instance *roomInstance) failDeliveryForDelete(cause error, earlier4410 bool) {
	if instance == nil {
		return
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.failDeliveryLocked(cause)
	instance.delivery.deleted, instance.delivery.deletedEarlier4410 = true, earlier4410
}

// deletedRoomClose is the close a delete gives admission's socket (earlierPageClose).
func deletedRoomClose(admission *schemaAdmission, earlier4410 bool) deleteClose {
	return earlierPageClose(admission.earlierPage, earlier4410, "the document was deleted")
}

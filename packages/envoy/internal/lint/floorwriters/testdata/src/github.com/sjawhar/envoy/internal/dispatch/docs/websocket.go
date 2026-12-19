package docs

// StoreUpdateStored is a room's own persistence, listed with both writers it calls.
func (a *servicePersistenceAdapter) StoreUpdateStored(classed bool) error {
	if !classed {
		return a.store.AppendUpdatesWithCredit() // allowed: a listed stored-content carrier
	}
	return a.store.AppendRoomFlush() // allowed: a listed stored-content carrier
}

// storeParked stores a room's parked and guarded bytes, listed with both writers it calls.
func (s *Service) storeParked(guarded bool) error {
	if guarded {
		return s.persistence.AppendGuardedUpdate() // allowed: a listed stored-content carrier
	}
	return s.persistence.AppendParkedUpdate() // allowed: a listed stored-content carrier
}

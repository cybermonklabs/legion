package docs // want `^floorwriters: floorwriters\.Callers names docs/upload_rebuild\.go#Service\.rebuildUpload calling RebuildTx, which it calls nowhere: drop the entry, or name the declaration that calls it now$`

// flushThrough stores a room's queued updates in a durable writer's transaction: a listed floor
// writer.
func (s *Service) flushThrough() error {
	return s.persistence.AppendRoomUpdatesTx() // allowed: a listed floor writer
}

// storeRepair stores a repair of the room's own state: a listed repair.
func (l *Ledger) storeRepair() error {
	return l.service.persistence.AppendUpdateTx() // allowed: a listed repair
}

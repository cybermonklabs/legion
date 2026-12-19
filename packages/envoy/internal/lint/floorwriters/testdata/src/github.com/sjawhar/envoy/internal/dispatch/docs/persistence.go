package docs

// PgVersioned stands in for the Postgres store.
type PgVersioned struct{}

// AppendUpdate is ygo's append, a batch of one of AppendUpdatesWithCredit: a listed delegation.
func (p *PgVersioned) AppendUpdate() error {
	return p.AppendUpdatesWithCredit() // allowed: a listed delegation
}

// AppendUpdatesWithCredit stores a room's updates.
func (p *PgVersioned) AppendUpdatesWithCredit() error { return nil }

// readsTheFloor calls a method of the store that stores no history.
func readsTheFloor(store VersionedStore) int {
	return store.ReadFloor() // allowed: a reader
}

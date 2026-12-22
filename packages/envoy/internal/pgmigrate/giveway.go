package pgmigrate

import "time"

// GiveWay is what a lock watch needs to cancel a maintenance backend that holds up the statement it
// watches: a migration, or one of the server's own index builds or drops, never waits for a
// rebuild or a cleanup vacuum. A blocker is cancelled only when it holds the key and carries the
// name, so a backend of another program, or one of the server's own that is no maintenance, is
// never signalled.
type GiveWay struct {
	// Namespace and Key are the two-int session advisory key every maintenance backend holds:
	// pg_locks locktype 'advisory', classid Namespace, objid Key, objsubid 2, granted.
	Namespace, Key int32
	// ApplicationPrefix is the start of every maintenance backend's application_name
	// (store.MaintenanceApplicationPrefix). A blocker is cancelled only when it holds the key and
	// carries the name.
	ApplicationPrefix string
	// Gave is told of each backend the watch signalled, once, on the watch's goroutine.
	Gave func(GaveWay)
}

// GaveWay is one maintenance backend a lock watch signalled.
type GaveWay struct {
	PID          uint32
	BackendStart time.Time
	Application  string
	Waiter       string // the watched statement's Migration.Name
	Lock         string // "<mode> on <object>" of the waiter's ungranted lock
}

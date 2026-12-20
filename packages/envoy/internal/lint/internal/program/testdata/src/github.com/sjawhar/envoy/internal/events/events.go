package events // want package:`\Q") internal/events (declares 2, imports internal/store): events.Log.Write {event}; events.Append {returns 0 (result 0 of call 0), 0 store.Record arg 1 unread}; type events.Log {Write} | internal/store (declares 2): store.Record {returns 0 (unread call internal/store.Writer.Write error), 0 store.Writer.Write -> events.Log.Write arg 0 unread}}\E$`

import "github.com/sjawhar/envoy/internal/store"

// Log implements store.Writer, in a package that imports store: a call of store.Writer.Write
// reaches Log.Write where a closure holds both packages, and nowhere else.
type Log struct{}

// Write appends an event.
func (Log) Write(id string) error {
	_ = "insert into events (id) values ($1)"
	return nil
}

// Append records id through a Log.
func Append(id string) error {
	return store.Record(Log{}, id)
}

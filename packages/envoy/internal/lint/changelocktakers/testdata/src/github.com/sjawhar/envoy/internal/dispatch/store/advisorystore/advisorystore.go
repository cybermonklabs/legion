// Package advisorystore stands in for the advisory lock registry: its take of the change log's
// lock.
package advisorystore

// Take is one take of a row's lock.
type Take struct {
	sql string
}

// SQL is the statement the take sends.
func (t Take) SQL() string { return t.sql }

// LockDeliveryChangeLog takes the change log's lock.
func LockDeliveryChangeLog() Take { return Take{sql: `select pg_advisory_xact_lock(6900, 0)`} }

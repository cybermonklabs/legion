package store

import (
	"strconv"
	"time"
)

// StatementTimeout is d as a statement_timeout holds it: whole milliseconds, never under one,
// since a statement_timeout of 0 turns the bound off. A caller that names the bound in force -
// in a message, say - names this rather than d.
func StatementTimeout(d time.Duration) time.Duration {
	return time.Duration(max(d.Milliseconds(), 1)) * time.Millisecond
}

// AtLeastMilliseconds is d as a statement_timeout or lock_timeout that must not fire before d has
// passed, such as one set from the time left before a cutoff: whole milliseconds rounded up, where
// StatementTimeout rounds down. Its caller reads a bound that fired as d having passed, so it fires
// at or after d, at most a millisecond late, and it is never 0, which turns the bound off, for any
// d above 0. A unit finer than ms does not help: Postgres rounds a '500us' to the nearest
// millisecond.
func AtLeastMilliseconds(d time.Duration) int64 {
	return int64((d + time.Millisecond - 1) / time.Millisecond)
}

// StatementTimeoutSetting is the `set local` that bounds each later statement of a transaction
// to d, as StatementTimeout holds it, written as a bare number of milliseconds. Not d.String():
// Go writes a minute or more as "1m0s" and less than a millisecond as "500µs", and Postgres
// refuses both for statement_timeout (invalid value for parameter "statement_timeout").
func StatementTimeoutSetting(d time.Duration) string {
	return "set local statement_timeout = " + strconv.FormatInt(StatementTimeout(d).Milliseconds(), 10)
}

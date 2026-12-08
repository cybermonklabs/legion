// Package migrationtime holds the one observer of the migrations a process applies: each place
// that applies one migration's statements reports a Run, and an observer, when one is set, is
// given it. No observer is set unless a process sets one, and a production process sets none, so
// a migration there pays one atomic load and a nil check, allocates nothing and sends no statement.
//
// A place that reports asks Observed first and builds nothing (no Run, no copy of its
// connection's configuration) unless it answers true:
//
//	var start time.Time
//	observed := migrationtime.Observed()
//	if observed {
//		start = time.Now()
//	}
//	err := apply()
//	if observed {
//		migrationtime.Report(migrationtime.Run{Database: database, Version: version, Name: name,
//			Start: start, Seconds: time.Since(start).Seconds(), Failed: err != nil})
//	}
//
// A test binary that links testdbcost, and runs with its directory set, sets the observer at its
// start, so every migration that binary applies is recorded whoever applies it, with no
// registration of the test's own.
//
// It is a public package of the envoy module, and imports the standard library alone, so that the
// daemon module's stores import it as they import testpool and link nothing more.
package migrationtime

import (
	"sync/atomic"
	"time"
)

// Run is one migration a process applied.
type Run struct {
	// Database is the name of the database the migration ran on, as the connection's
	// configuration names it; reading it sends no query.
	Database string
	// Version is the migration's version: a set's number (1, 2, …) or a timestamp version of 14
	// digits (20261117064152).
	Version int64
	// Name is the migration's name.
	Name string
	// Start is when the place began to apply the migration.
	Start time.Time
	// Seconds is how long applying it took.
	Seconds float64
	// Failed is whether applying it returned an error.
	Failed bool
}

// observer is the function each Report calls, or nil, as it is unless Observe set one.
var observer atomic.Pointer[func(Run)]

// Observe sets fn as the observer, or clears it when fn is nil, and returns the observer it
// replaced, or nil where none was set. A caller that sets its own observer for a while puts the
// one it replaced back with a second Observe.
func Observe(fn func(Run)) func(Run) {
	var next *func(Run)
	if fn != nil {
		next = &fn
	}
	previous := observer.Swap(next)
	if previous == nil {
		return nil
	}
	return *previous
}

// Observed reports whether an observer is set.
func Observed() bool {
	return observer.Load() != nil
}

// Report gives r to the observer, and does nothing where none is set.
func Report(r Run) {
	if fn := observer.Load(); fn != nil {
		(*fn)(r)
	}
}

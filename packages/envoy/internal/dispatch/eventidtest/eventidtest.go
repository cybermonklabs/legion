// Package eventidtest shares the parsed SQL reader that the migration event-id guard uses.
// It is an ordinary package because Go cannot share test-only code across packages.
//
// The guards check parts of the safe horizon's proof (internal/dispatch/events/horizon.go, "Safe
// horizon"): an event id is drawn only by the column default of the insert that writes its row, so
// the writer holds RowExclusiveLock on events before it holds the id. horizon.go's coverage
// statement says which parts each guard checks; review covers the rest.
package eventidtest

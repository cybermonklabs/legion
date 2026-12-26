package storetest

import "github.com/sjawhar/envoy/internal/dispatch/store"

// DoneHistoryGate is a history gate that holds every history fill, as each test database reads:
// its migrations ran on an empty event log, so each history fill's progress row records done.
func DoneHistoryGate() *store.HistoryGate {
	gate := store.NewHistoryGate()
	gate.MarkDone(store.AllHistoriesDone)
	return gate
}

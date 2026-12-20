package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WriteOwedIssueSearch writes what each spec version database holds owes its issue's keyword vector
// (store.Store.WriteOwedIssueSearch) until no batch is left, as the server's worker does within a
// second of the version: a spec version writes no issues row in its own transaction, so a test that
// reads an issue's vector after a spec write runs this first.
func WriteOwedIssueSearch(t testing.TB, database *store.Store) {
	t.Helper()
	for {
		written, more, err := database.WriteOwedIssueSearch(t.Context())
		if err != nil {
			t.Fatalf("write the owed issue search: %v", err)
		}
		if written == 0 && !more {
			return
		}
	}
}

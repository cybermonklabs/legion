//go:build !testhooks

package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// armConflictFaults does nothing: the production build has no write-conflict hook to arm.
func (*server) armConflictFaults() {}

// writeAttemptRequestID answers none: the production build traces no write attempt.
func (*server) writeAttemptRequestID() string { return "" }

// writeAttemptTraced is empty: the production build traces no write attempt.
type writeAttemptTraced struct{}

// traceWriteAttempt traces nothing and arms no fault.
func (*server) traceWriteAttempt(*http.Request, string, int, *store.Attempt) writeAttemptTraced {
	return writeAttemptTraced{}
}

// recordWriteAttempt records nothing and leaves nothing to add after the runner's wait.
func (*server) recordWriteAttempt(*http.Request, writeAttemptTraced, int, *store.Attempt) func() {
	return nil
}

// beforeWriteAttempt refuses nothing: no test sets a check before an attempt in this build.
func (*server) beforeWriteAttempt(*http.Request, int) error { return nil }

// testWriteAttemptWait answers no wait: the wait before a write's next attempt stays random.
func (*server) testWriteAttemptWait() (time.Duration, bool) { return 0, false }

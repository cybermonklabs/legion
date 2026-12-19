package api

import "time"

// asksTestOptions holds the asks module's part of testServerOptions.
type asksTestOptions struct {
	// inboxStatementBound is the mark-all's and the dismissal's statement_timeout
	// (server.inboxStatementBound); zero keeps production's inboxReadStatementTimeout. A case that
	// holds a dismissal behind a lock of its own passes pastTheRun (seedHeldInboxRead).
	inboxStatementBound time.Duration
}

func asksTestServed(options asksTestOptions, served *server) {
	served.inboxStatementBound = options.inboxStatementBound
}

package api

// serverSessionsState holds what this process has recorded of the sessions broker-issued tokens
// proved.
type serverSessionsState struct {
	// sessionRecords is what recordSessionToken knows a row holds for the sessions it saw last, so
	// a session's later requests repeat no tie and no reach of a private project (broker_token.go).
	sessionRecords sessionRecords
}

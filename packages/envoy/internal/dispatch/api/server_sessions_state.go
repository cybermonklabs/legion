package api

// serverSessionsState holds what this process has recorded of the sessions broker-issued tokens
// proved.
type serverSessionsState struct {
	// sessionRecords is the person each of the sessions recordSessionToken saw last is tied to, so
	// a session's later requests repeat no tie (broker_token.go).
	sessionRecords sessionRecords
}

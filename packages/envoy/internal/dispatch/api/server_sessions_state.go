package api

// serverSessionsState holds what this process has recorded of the sessions broker-issued tokens
// proved.
type serverSessionsState struct {
	// sessionRecords is what recordSessionToken has written for each session in this process, so
	// it writes each fact once (broker_token.go).
	sessionRecords sessionRecords
}

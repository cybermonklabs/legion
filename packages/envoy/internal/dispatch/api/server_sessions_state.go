package api

// serverSessionsState holds what this process has recorded of the sessions broker-issued tokens
// proved.
type serverSessionsState struct {
	sessionRecords sessionRecords
}

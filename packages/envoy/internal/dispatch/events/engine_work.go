package events

import "github.com/sjawhar/envoy/internal/dispatch/model"

// The broker recognizes this wrapper without putting a marker into the JSON payload.
type architectEventPayload struct {
	envelope any
}

// EngineWorkEvent carries the caller's typed architect envelope and, when engine is not nil,
// its typed daemon envelope. Neither caller-supplied envelope owns the database identity.
func EngineWorkEvent(row model.Event, architect, engine any) model.Event {
	row.Payload = architectEventPayload{envelope: architect}
	row.Engine = engine
	return row
}

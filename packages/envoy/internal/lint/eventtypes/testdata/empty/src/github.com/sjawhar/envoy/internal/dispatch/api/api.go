package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// Closed sets a field of the event that is no type.
func Closed() model.Event {
	return model.Event{Kind: "issue.closed"}
}

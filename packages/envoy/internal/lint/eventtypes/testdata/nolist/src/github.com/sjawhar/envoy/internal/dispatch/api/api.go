package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// Closed writes a type no list the server reaches can hold.
func Closed() model.Event {
	return model.Event{Type: "issue.closed"}
}

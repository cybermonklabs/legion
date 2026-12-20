package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// Planted writes a type an unread list cannot hold, which is not reported.
func Planted() model.Event {
	return model.Event{Type: "planted.unjudged"}
}

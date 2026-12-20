package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// Planted writes a type the list lacks, which each pass of cmd/dispatch reports.
func Planted() model.Event {
	return model.Event{Type: "planted.api"}
}

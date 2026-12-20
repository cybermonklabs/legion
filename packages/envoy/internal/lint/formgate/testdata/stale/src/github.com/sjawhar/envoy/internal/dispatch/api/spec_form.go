package api

import "github.com/sjawhar/envoy/internal/dispatch/docs"

// NewSpecForm no longer sets the gate of its document service.
func NewSpecForm(documents *docs.API) { // want `^formgate: formgate\.FormGateSetter names internal/dispatch/api/spec_form\.go: NewSpecForm, which sets the form gate 0 times where the census says 1: drop the entry, or name the setter where it is now$`
	_ = documents
}

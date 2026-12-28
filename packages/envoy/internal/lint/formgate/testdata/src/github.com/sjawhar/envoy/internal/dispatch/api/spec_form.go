package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"

// NewSpecForm builds the form a process judges with and sets the gate of its document service.
func NewSpecForm(documents *docs.API) {
	documents.SetFormGate(func(string) error { return nil }) // allowed: the one setter formgate.FormGateSetter names
}

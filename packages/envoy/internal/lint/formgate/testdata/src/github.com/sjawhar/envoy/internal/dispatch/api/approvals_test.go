package api

import "github.com/sjawhar/envoy/internal/dispatch/docs"

// openAskDirectly opens an ask and sets a gate directly, as a test does on purpose.
func openAskDirectly(exec func(string, ...any), documents *docs.API) {
	exec(`insert into asks (id, state) values ($1, 'open')`) // allowed: a test file is outside the rule
	documents.SetFormGate(func(string) error { return nil }) // allowed: a test file is outside the rule
}

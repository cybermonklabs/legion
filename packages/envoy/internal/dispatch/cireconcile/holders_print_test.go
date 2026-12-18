package cireconcile

import (
	"testing"

	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this package's holders: each holds the probe in every box field, and its
// twins have the same shape with the probe as a string there (redacttest.PrintTest).
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	words := redact.NewRemoteText(redacttest.Words)
	type errorTwin = struct {
		Type    string        `json:"type"`
		Message string        `json:"message"`
		Path    []pathSegment `json:"path"`
	}
	type answerTwin = struct {
		Data   map[string]*rollupField `json:"data"`
		Errors []errorTwin             `json:"errors"`
	}
	entry := rollupError{Type: words, Message: words}
	twin := errorTwin{Type: redacttest.Words, Message: redacttest.Words}
	for _, h := range []redacttest.Holder{
		{Name: "cireconcile.rollupError", Kind: "fields", Boxed: entry, Same: twin, Exported: twin},
		{
			Name:     "cireconcile.rollupAnswer",
			Kind:     "fields",
			Boxed:    rollupAnswer{Errors: []rollupError{entry}},
			Same:     answerTwin{Errors: []errorTwin{twin}},
			Exported: answerTwin{Errors: []errorTwin{twin}},
		},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}

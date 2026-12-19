package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// documentsTestOptions holds the documents module's part of testServerOptions.
type documentsTestOptions struct {
	// specRoots names the roots of The Spec (DISPATCH_SPEC_ROOTS), issue keys separated by commas;
	// empty is the deployment that names none, whose form gate covers no document.
	specRoots string
}

func documentsTestInput(t testing.TB, options documentsTestOptions, origins text.Origins, documentService docs.API, input *DepsInput) {
	input.SpecForm = specFormOn(t, options.specRoots, origins, documentService)
}

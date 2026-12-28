package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type documentsTestOptions struct {
	specRoots          string
	documentDeleteFile string
}

func documentsTestInput(t testing.TB, options documentsTestOptions, origins text.Origins, documentService docs.API) DocumentsDepsInput {
	return DocumentsDepsInput{
		SpecForm:           specFormOn(t, options.specRoots, origins, documentService),
		DocumentDeleteFile: options.documentDeleteFile,
	}
}

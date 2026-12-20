package errorbody_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/errorbody"
)

// A made-up code and body: an apicode.Code and an apicode.Condition literal, in api and
// in routes, and an errorBody literal outside the two writers (the plant in writeError, one at
// package level, one of routes' own type, and one in a writeVersionedError of routes, which is not
// api's writer) are reported; the writer's one literal, the test hooks' writer in api and in
// routes and its function literal, a slice of codes, an element whose type is left out, package
// apicode's own literals, a code written as a string, a body of its own through WriteJSON whose
// code is named through refusalPair or through the code's own name, and a test file are not.
func TestACodeOrABodyOutsideItsWritersIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), errorbody.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/api/apicode",
		"github.com/sjawhar/envoy/internal/dispatch/routes")
}

// A writeVersionedError that holds two errorBody literals is reported at its name, and a package
// api whose writeVersionedError is gone at its first file's package clause.
func TestAWriterOfAnotherCountIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"counts", "gone"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), errorbody.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
	}
}

package dbunavailable_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/dbunavailable"
)

// A handler that names apicode.DatabaseUnavailable to return it as a refusal or to write its name,
// one that names it through a renamed import or a dot import, a package-level var that holds it
// and a layerRefusalCodes of another receiver than apiRoute are reported. writeDatabaseUnavailable
// and apiRoute.layerRefusalCodes, each naming it once, a store helper's errDatabaseUnavailable,
// another code, a local variable of the code's name, a test file of api and another package are
// not.
func TestANameOfTheMissingStoresCodeOutsideTheLayerIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), dbunavailable.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/routes")
}

// A place that names the code twice is reported at its declaration, and so is one that names it
// no longer; a place gone from package api is reported at the package clause of its first file.
func TestAPlaceThatDoesNotNameTheCodeOnceIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"twice", "gone"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), dbunavailable.Analyzer,
			"github.com/sjawhar/envoy/internal/dispatch/api")
	}
}

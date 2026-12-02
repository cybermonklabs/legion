package routefiles_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/routefiles"
)

// The rule of the deleted TestEachRouteIsDeclaredInTheFileItsNameNames: a route declared in a
// file of another route's name (the plant, a routeDecl and a routeRow), each route of a route file
// that declares two, a declaration outside any route file, a pattern that names no file, and a
// declaration whose route the rule cannot read are reported; a routeDecl and a routeRow each in
// its own file, a pattern a constant names, the index row, a route the file its name names
// declares alone though another file declares it too, and a test file's declaration are not.
func TestARouteOutsideTheFileItsNameNamesIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), routefiles.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
}

package routefacts_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/routefacts"
)

// The rule of the deleted TestNoTableOutsideARouteFileIsKeyedByAV2Route, with its control: a key
// that names an /api/v2 route, written as a literal, a constant, a + of a net/http method and a
// literal, a variable of the package, and a constant and a variable of another package (the plant
// after getRouteIndex among them), is reported; an /api/v1 key, a key of no /api/v2 path or of
// another method, a key built at run time, a struct field's name, a route file's table and a test
// file's table are not.
func TestATableKeyedByAV2RouteOutsideTheRouteFilesIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), routefacts.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
}

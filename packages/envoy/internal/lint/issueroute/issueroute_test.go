package issueroute_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/issueroute"
)

// A statement that writes an issue's route (the plant in lockCommentOwner, an update over several
// lines, an insert, a copy and updates under an alias, only and a schema, one built from a
// constant and one around a call), in api, in the PATCH's own file and in another package, and a
// set("route", ...) call outside the PATCH are reported; the PATCH's one call, another column, a
// read of the route, a test file, a method named set and the rule's own pattern are not.
func TestAWriteOfTheRouteOutsideThePatchIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), issueroute.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}

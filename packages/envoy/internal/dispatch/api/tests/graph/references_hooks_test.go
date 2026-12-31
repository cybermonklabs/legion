//go:build testhooks

package graph_test

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it moves the process's display parser version (pmdoc.SetDisplayTreeVersionForTest).
func TestADeployOfANewDisplayParserVersionChangesTheIssueReferencesETag(t *testing.T) {
	handler, issueKey, _ := issueReferencesNameFixture(t)
	target := "/api/v1/issues/" + issueKey + "/references"
	before := apitest.ListETagOf(t, testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true}), "GET "+target)

	restore := pmdoc.SetDisplayTreeVersionForTest(pmdoc.DisplayTreeVersion + 1)
	defer restore()
	answered := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Etag: before})
	what := fmt.Sprintf("GET %s at display parser version %d", target, pmdoc.DisplayTreeVersionNow())
	if got := apitest.ListETagOf(t, answered, what); got == before {
		t.Errorf("%s answers the ETag %s the version before it gave", what, before)
	}
}

//go:build testhooks

package rest_test

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

// A deploy that reads markdown differently moves both validators, however the answers themselves
// come out: the display parser version is hashed into each, so no ETag the build before it gave is
// matched by this one.
//
// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it moves the process's display parser version (pmdoc.SetDisplayTreeVersionForTest).
func TestADeployOfANewDisplayParserVersionChangesBothListETags(t *testing.T) {
	handler := testserver.NewTestHandler(t)
	_, comments, feed := apitest.ListTargets(t, handler, "PRSRL", 2)
	for _, list := range []struct{ name, target string }{
		{"the comment list", comments},
		{"the activity feed", feed},
	} {
		t.Run(list.name, func(t *testing.T) {
			before := apitest.ListETagOf(t, testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: true}), "GET "+list.target)

			restore := pmdoc.SetDisplayTreeVersionForTest(pmdoc.DisplayTreeVersion + 1)
			defer restore()
			answered := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: true, Etag: before})
			what := fmt.Sprintf("GET %s at display parser version %d", list.target, pmdoc.DisplayTreeVersionNow())
			if got := apitest.ListETagOf(t, answered, what); got == before {
				t.Errorf("%s answers the ETag %s the version before it gave", what, before)
			}
		})
	}
}

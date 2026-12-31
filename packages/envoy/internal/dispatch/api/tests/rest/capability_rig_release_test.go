//go:build testhooks

package rest_test

import (
	"runtime"
	"testing"
	"weak"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACapabilityRigsServerGoesWhenItsCaseEnds(t *testing.T) {
	t.Parallel()
	ended := make(chan weak.Pointer[api.ServerForTest], 1)
	t.Run("the case", func(t *testing.T) {
		t.Parallel()
		var served weak.Pointer[api.ServerForTest]
		testcleanup.Add(t, func() { ended <- served })
		check, _ := testserver.CapabilityTwins(t, testserver.CapabilityFixture(t), testserver.TestServerOptions{Tracer: apitest.RequestTracer{}})
		served = weak.Make(check.Served)
	})
	t.Run("a case beside it", func(t *testing.T) {
		t.Parallel()
		served := testwait.Receive(t, "the case to end", ended)
		testwait.Eventually(t, "the server of the ended case to be collected while its test still runs", func() bool {
			runtime.GC()
			return served.Value() == nil
		})
	})
}

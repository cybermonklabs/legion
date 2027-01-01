//go:build testhooks

package rest_test

import (
	"runtime"
	"testing"
	"weak"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it forces collections of the whole process (runtime.GC) and holds the ended case's server to going in them.
func TestACapabilityRigsServerGoesWhenItsCaseEnds(t *testing.T) {
	var ended *testing.T
	var served weak.Pointer[api.ServerForTest]
	t.Run("the case", func(t *testing.T) {
		rig := testserver.NewCapabilityServingRig(t, testserver.TestServerOptions{
			Store:  storetest.OpenFilled(t, testserver.CapabilityFixture(t)),
			Tracer: apitest.RequestTracer{},
		}, true)
		ended, served = t, weak.Make(rig.Served)
	})
	testwait.Eventually(t, "the server of the ended case to be collected while its test is still held", func() bool {
		runtime.GC()
		return served.Value() == nil
	})
	runtime.KeepAlive(ended)
}

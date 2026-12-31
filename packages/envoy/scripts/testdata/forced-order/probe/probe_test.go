// Package probe is the fixture package forced-order.test.sh builds on each fixture build: its test
// prints what the build compiled in and what the run hands it.
package probe

import (
	"os"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
)

func TestForcedOrderProbe(t *testing.T) {
	t.Logf("probe set=%s", server.MeasureSet())
	t.Logf("probe digest=%s", server.MeasureSourceDigest())
	for _, name := range []string{
		"ENVOY_FORCED_ORDER_NATS_VERSION",
		"ENVOY_FORCED_ORDER_BUILD",
		"ENVOY_FORCED_ORDER_PATCH_SHA256",
		"ENVOY_FORCED_ORDER_MODULE_SUM",
		"ENVOY_FORCED_ORDER_REVERTED",
	} {
		if value, ok := os.LookupEnv(name); ok {
			t.Logf("probe %s=%s", name, value)
		} else {
			t.Logf("probe %s unset", name)
		}
	}
}

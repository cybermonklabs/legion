//go:build testhooks

package delivery_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func endRelayGeneration(relay *core.EventStreamRelayForTest) {
	core.EventStreamRelayMuForTest(relay).Lock()
	defer core.EventStreamRelayMuForTest(relay).Unlock()
	if core.EventStreamRelayGenerationForTest(relay) != nil {
		core.EventStreamRelayEndLockedForTest(relay, core.EventStreamRelayGenerationForTest(relay))
	}
}

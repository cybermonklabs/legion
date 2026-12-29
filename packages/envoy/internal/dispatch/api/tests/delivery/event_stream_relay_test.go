//go:build testhooks

package delivery_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func endRelayGeneration(relay *api.EventStreamRelayForTest) {
	api.EventStreamRelayMuForTest(relay).Lock()
	defer api.EventStreamRelayMuForTest(relay).Unlock()
	if api.EventStreamRelayGenerationForTest(relay) != nil {
		api.EventStreamRelayEndLockedForTest(relay, api.EventStreamRelayGenerationForTest(relay))
	}
}

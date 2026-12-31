//go:build testhooks

package delivery_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func endRelayGeneration(relay *events.EventStreamRelay) {
	letGo := relay.HoldForTest()
	defer letGo()
	relay.EndHeldForTest()
}

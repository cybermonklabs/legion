//go:build testhooks

package telemetrytest

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
)

// OutboxEnvelope is outbox.Envelope, which only a build with the tag testhooks holds. Without the
// tag it answers an error that names the tag.
func OutboxEnvelope(event model.Event, slug string) (contracts.Envelope, []string, error) {
	return outbox.Envelope(event, slug)
}

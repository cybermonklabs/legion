package webhook

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
)

// WithBodies has GitHubHandler carry, when on is true, GitHub's event and its body as GitHub sent
// it on each envelope of a non-CI kind it publishes (contracts.GithubEnvelopes), as
// ENVOY_GITHUB_BODIES asks (GitHubWebhook.Bodies). Off, or without the option, the envelopes are
// what they were before bodies.
func WithBodies(on bool) GitHubOption {
	return func(o *githubOptions) { o.bodies = on }
}

// deliveryBody is how one delivery's envelopes carry its body: whole until one of them cannot, and
// from then on as the marker (contracts.GithubBodyMarker), since every envelope of a delivery
// carries the same body. input is the delivery and size its body's bytes.
type deliveryBody struct {
	input contracts.GithubEnvelopeInput
	size  int
	// omitted is why the delivery's envelopes go as markers, empty while they go whole.
	omitted string
}

// prepare is item as the route publishes it: as it is where it carries no body, and as its marker
// where an earlier envelope of the delivery went as one or where its encoding is above the hub's
// max payload less contracts.GithubBodyHeadroom. The session relay republishes a stored message
// with headers of its own, so a body stored whole within that headroom would reach no session.
// Where publisher reads no max payload, only the hub's refusal (omit) makes a marker.
func (b *deliveryBody) prepare(ctx context.Context, publisher Publisher, item contracts.Envelope) contracts.Envelope {
	if item.GithubBody == "" {
		return item
	}
	if b.omitted == "" {
		maxPayload, known := publisher.MaxPayload(ctx)
		if !known {
			return item
		}
		encoded, err := json.Marshal(item)
		if err != nil || int64(len(encoded)) <= maxPayload-contracts.GithubBodyHeadroom {
			return item
		}
		b.omitted = fmt.Sprintf("an envelope of %d bytes is past the hub's max payload of %d bytes less %d bytes of headroom",
			len(encoded), maxPayload, contracts.GithubBodyHeadroom)
	}
	return contracts.GithubBodyMarker(item, b.input, b.size, b.omitted)
}

// omit is item, which the hub refused as too large whole (bus.ErrTooLarge, why), as its marker, and
// has every later envelope of the delivery go as one: the same body would be refused again on each,
// and on every redelivery.
func (b *deliveryBody) omit(item contracts.Envelope, why string) contracts.Envelope {
	b.omitted = why
	return contracts.GithubBodyMarker(item, b.input, b.size, why)
}

// fields is what a `github published` line of item writes of its body: body= whole, omitted (the
// marker) or none, and body_bytes= the size of the delivery's body whatever item carries, so the
// stream's growth with bodies on can be reckoned from the lines of a listener with them off.
func (b *deliveryBody) fields(item contracts.Envelope) string {
	state := "none"
	switch {
	case item.GithubBody != "":
		state = "whole"
	case item.GithubBodyOmitted != nil:
		state = "omitted"
	}
	return fmt.Sprintf(" body=%s body_bytes=%d", state, b.size)
}

package webhook

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
)

// WithBodies adds the projected pull request, review and push bodies used by Dispatch's merge
// window. It does not affect the capped payload or the separate CI copies.
func WithBodies(on bool) GitHubOption {
	return func(o *githubOptions) { o.bodies = on }
}

// deliveryBody keeps the size of the original webhook and uses the same omission marker for all
// later copies once a projection is too large to publish.
type deliveryBody struct {
	input contracts.GithubEnvelopeInput
	size  int
	// omitted is why the delivery's envelopes go as markers, if any.
	omitted string
}

// prepare is item as the route publishes it: as it is where it carries no body, and as its marker
// where an earlier envelope of the delivery went as one or where its encoding is above the hub's
// max payload less contracts.GithubBodyHeadroom. The session relay republishes a stored message
// with headers of its own, so a message within that headroom may not reach a session.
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

// omit replaces a projection the hub refused with its marker and does the same for later copies.
func (b *deliveryBody) omit(item contracts.Envelope, why string) contracts.Envelope {
	b.omitted = why
	return contracts.GithubBodyMarker(item, b.input, b.size, why)
}

// fields logs the original webhook body size and, when published, the projected JSON size.
func (b *deliveryBody) fields(item contracts.Envelope) string {
	state := "none"
	switch {
	case item.GithubBody != "":
		return fmt.Sprintf(" body=projected body_bytes=%d body_projection_bytes=%d", b.size, len(item.GithubBody))
	case item.GithubBodyOmitted != nil:
		state = "omitted"
	}
	return fmt.Sprintf(" body=%s body_bytes=%d", state, b.size)
}

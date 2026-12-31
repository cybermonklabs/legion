package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"log"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func WithBodies(on bool) GitHubOption {
	return func(o *githubOptions) { o.bodies = on }
}

type deliveryBody struct {
	input   contracts.GithubEnvelopeInput
	size    int
	omitted string
}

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

func (b *deliveryBody) omit(item contracts.Envelope, why string) contracts.Envelope {
	b.omitted = why
	return contracts.GithubBodyMarker(item, b.input, b.size, why)
}

// copyOmitted logs a body copy that went as the omitted marker, or, where left is the refusal of a
// copy too large to send, one this attempt left out: the copy's readers then read the delivery's
// object from GitHub (copy=marker) or get no copy of the delivery (copy=left_out), and the line
// counts how often. The delivery, event and body size are those of the marker the copy repeats,
// which the attempt that stored the delivery made, and so is the reason of a copy that went as it.
// A copy left out with its body whole names its own event, and this request's delivery (the
// stream holds it under the same) and body size.
func (b *deliveryBody) copyOmitted(item contracts.Envelope, left error) {
	if !contracts.IsGithubBodySubject(item.Topic) || left == nil && item.GithubBodyOmitted == nil {
		return
	}
	delivery, event, size, reason, copied := b.input.Delivery, item.GithubEvent, int64(b.size), "", "marker"
	if marker := item.GithubBodyOmitted; marker != nil {
		delivery, event, size, reason = marker.Delivery, marker.Event, marker.BodyBytes, marker.BodyOmitted
	}
	if left != nil {
		reason, copied = left.Error(), "left_out"
	}
	if event == "" {
		event = b.input.Event
	}
	log.Printf("github body copy omitted delivery=%q event=%s topic=%s body_bytes=%d reason=%q copy=%s",
		delivery, event, item.Topic, size, reason, copied)
}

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

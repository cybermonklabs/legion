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

// copyOmitted logs a body copy that went as the omitted marker: the copy's readers then read the
// delivery's object from GitHub, and the line counts how often.
func (b *deliveryBody) copyOmitted(item contracts.Envelope) {
	if item.GithubBodyOmitted == nil || !contracts.IsGithubBodySubject(item.Topic) {
		return
	}
	log.Printf("github body copy omitted delivery=%q event=%s topic=%s body_bytes=%d reason=%q",
		b.input.Delivery, b.input.Event, item.Topic, b.size, item.GithubBodyOmitted.BodyOmitted)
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

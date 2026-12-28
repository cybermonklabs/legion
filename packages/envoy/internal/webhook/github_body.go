package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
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
	item = contracts.GithubBodyMarker(item, b.input, b.size, b.omitted)
	if strings.HasSuffix(item.Topic, "."+contracts.GithubBodyKind) {
		item.GithubBodyOmitted.BodyOmitted = "a different reason on the body copy"
	}
	return item
}

func (b *deliveryBody) omit(item contracts.Envelope, why string) contracts.Envelope {
	b.omitted = why
	return contracts.GithubBodyMarker(item, b.input, b.size, why)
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

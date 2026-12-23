package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

// An individual session can identify itself; the destination carries no credential that
// proves it can see another private session. Role destinations receive the public list.
func askReplyRecipient(dest destination) string {
	if dest.forward != nil {
		return ""
	}
	id, _ := strings.CutPrefix(dest.subject, contracts.AgentTopicPrefix)
	return id
}

type askReplyProjection struct {
	all, public   []string
	publicPayload string
}

func prepareAskReplyProjection(ctx context.Context, deps Deps, event model.Event) (*askReplyProjection, error) {
	if event.Type != "comment.created" || deps.PublicAskSessions == nil {
		return nil, nil
	}
	all := payloadStrings(event.Payload, "ask_sessions")
	if len(all) == 0 {
		return nil, nil
	}
	public, err := deps.PublicAskSessions(poolguard.ForConcurrentWorker(ctx), all)
	if err != nil {
		return nil, fmt.Errorf("check ask follower visibility: %w", err)
	}
	if slices.Equal(all, public) {
		return nil, nil
	}
	if public == nil {
		public = []string{}
	}
	return &askReplyProjection{all: all, public: public}, nil
}

// payload returns an override to the envelope, never a change to the stored event.
func (p *askReplyProjection) payload(original, recipient string) (string, error) {
	if p == nil {
		return "", nil
	}
	own := recipient != "" && slices.Contains(p.all, recipient) && !slices.Contains(p.public, recipient)
	if !own && p.publicPayload != "" {
		return p.publicPayload, nil
	}
	visible := p.public
	if own {
		visible = make([]string, 0, len(p.public)+1)
		for _, id := range p.all {
			if id == recipient || slices.Contains(p.public, id) {
				visible = append(visible, id)
			}
		}
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(original), &envelope); err != nil {
		return "", fmt.Errorf("decode ask reply envelope: %w", err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(envelope["payload"], &payload); err != nil {
		return "", fmt.Errorf("decode ask reply payload: %w", err)
	}
	if payload == nil {
		return "", errors.New("ask reply envelope has no payload")
	}
	payload["ask_sessions"], _ = json.Marshal(visible) // A list of strings always encodes.
	value, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	envelope["payload"] = value
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return "", fmt.Errorf("encode projected ask reply: %w", err)
	}
	if !own {
		p.publicPayload = string(encoded)
		return p.publicPayload, nil
	}
	return string(encoded), nil
}

func projectAskReplyCopies(ctx context.Context, deps Deps, batch []*batchEvent) {
	for _, item := range batch {
		if len(item.destinationsOf) == 0 {
			continue
		}
		p, err := prepareAskReplyProjection(ctx, deps, item.event)
		if err == nil && p != nil {
			for i := range item.destinationsOf {
				dest := &item.destinationsOf[i]
				if dest.intent != nil || dest.waiting {
					continue
				}
				if _, sent := item.delivered[dest.subject]; sent {
					continue
				}
				dest.copyPayload, err = p.payload(item.item.Payload, askReplyRecipient(*dest))
				if err != nil {
					break
				}
			}
		}
		if err != nil {
			for i := range item.destinationsOf {
				if item.destinationsOf[i].intent == nil {
					item.destinationsOf[i].waiting = true
				}
			}
			item.resolveErr = errors.Join(item.resolveErr, err)
			item.resolveLost = item.resolveLost || lostToContextEnd(ctx, err)
		}
	}
}

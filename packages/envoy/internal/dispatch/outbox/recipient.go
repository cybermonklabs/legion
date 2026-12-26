//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-10021
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// RecipientMayReadEnvelope authorizes a trusted Dispatch envelope against its authoritative stored row.
func (deps Deps) RecipientMayReadEnvelope(ctx context.Context, q store.Queryer, actor model.Actor, item contracts.Envelope) (bool, error) {
	if item.Source != "dispatch" {
		return true, nil
	}
	required, err := deps.recipientAccessRequired(ctx, q)
	if err != nil || !required {
		return !required && err == nil, err
	}
	table, id, err := envelopeRecipientRow(item)
	if err != nil {
		return false, err
	}
	return deps.RecipientMayReadStored(ctx, q, actor, table, id)
}

func (deps Deps) recipientAccessRequired(ctx context.Context, q store.Queryer) (bool, error) {
	if deps.RecipientAccessRequired == nil || deps.RecipientMayReadStored == nil {
		return false, errors.New("recipient authorization requires both access policy functions")
	}
	return deps.RecipientAccessRequired(ctx, q)
}

func envelopeRecipientRow(item contracts.Envelope) (string, string, error) {
	if eventID, err := strconv.ParseInt(item.SourceEventID, 10, 64); err == nil && eventID > 0 && item.EventID == "dispatch-"+item.SourceEventID {
		return "events", item.SourceEventID, nil
	}
	if post, ok := bus.ParseDispatchPostEventID(item.SourceEventID); ok {
		if post.Kind == listenerwire.DispatchPostComment {
			return "comments", post.ID, nil
		}
		return "messages", post.ID, nil
	}
	var frame struct {
		DefinitionID string `json:"definition_id,omitempty"`
		Event        struct {
			Type    string `json:"type"`
			Payload struct {
				ID string `json:"id"`
			} `json:"payload"`
		} `json:"event"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &frame); err == nil {
		if frame.DefinitionID != "" {
			return "definitions", frame.DefinitionID, nil
		}
		if frame.Event.Payload.ID != "" {
			switch frame.Event.Type {
			case "message.created", "message.answered":
				return "messages", frame.Event.Payload.ID, nil
			case "comment.created", "comment.answered":
				return "comments", frame.Event.Payload.ID, nil
			}
		}
	}
	return "", "", fmt.Errorf("unproved Dispatch envelope identity %q", item.SourceEventID)
}

func recipientMayReceive(ctx context.Context, deps Deps, item contracts.Envelope, sessionID string) (bool, error) {
	var required bool
	err := deps.lanes.statement(func() error {
		var err error
		required, err = deps.recipientAccessRequired(ctx, deps.Store.Pool)
		return err
	})
	if err != nil || !required {
		return !required && err == nil, err
	}
	actor := model.Actor{Kind: "session", ID: sessionID}
	if sessionID != "" && deps.RecipientCredential != nil {
		actor, err = deps.RecipientCredential(ctx, sessionID)
		if err != nil {
			return false, err
		}
	}
	var allowed bool
	err = deps.lanes.statement(func() error {
		var err error
		allowed, err = deps.RecipientMayReadEnvelope(ctx, deps.Store.Pool, actor, item)
		return err
	})
	return allowed, err
}

func recipientDestination(ctx context.Context, deps Deps, item contracts.Envelope, forward *roleForward) (bool, error) {
	sessionID, own := strings.CutPrefix(item.Topic, contracts.AgentTopicPrefix)
	if forward != nil {
		if forward.skip != "" || forward.err != nil || forward.keptFor != "" {
			return true, nil
		}
		sessionID, own = forward.holder, true
	}
	if !own {
		return true, nil
	}
	allowed, err := recipientMayReceive(ctx, deps, item, sessionID)
	if err != nil || allowed || forward == nil {
		return allowed, err
	}
	role, roleTopic := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix)
	if !roleTopic || role == "" {
		return false, nil
	}
	var event struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
		return false, fmt.Errorf("decode withheld role event: %w", err)
	}
	if event.Type == model.ControllerFeedEventType {
		forward.heldState, forward.err = heldControllerVacant, errControllerVacant
	} else {
		forward.keptFor = role
	}
	return true, nil
}

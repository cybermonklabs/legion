package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// RecipientMayReadEnvelope authorizes a trusted Dispatch envelope against its authoritative stored row, and a
// comment's or a message's receiving session against what the writer of that row may see.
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
	target := envelopeTarget(table, item, actor.ID)
	if table == "events" {
		if target, err = roleThatAnswerNames(ctx, q, item, id); err != nil {
			return false, err
		}
	}
	return deps.RecipientMayReadStored(ctx, q, actor, table, id, target)
}

// roleThatAnswerNames is the role that the copy item of an answer's event reaches only because the answer's text names it,
// and empty for every other event. A role that the writer may not see the holder of counts as vacant for the answer, as it
// does for a post that is addressed to it.
func roleThatAnswerNames(ctx context.Context, q store.Queryer, item contracts.Envelope, eventID string) (string, error) {
	role := envelopeRole(item)
	if role == "" {
		return "", nil
	}
	var event struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
		return "", fmt.Errorf("decode the event on role %s: %w", role, err)
	}
	if event.Type != "ask.answered" {
		return "", nil
	}
	target := "role:" + role
	var named bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select coalesce((
				select e.payload->'named_targets' ? $2::text and coalesce(i.route, ai.route) is distinct from $2::text
				from events e
				left join issues i on i.key = e.issue_key
				left join artifacts ar on ar.id = e.artifact_id
				left join issues ai on ai.key = ar.issue_key
				where e.id = $1::bigint), false)`, eventID, target).Scan(&named)
	})
	if err != nil {
		return "", fmt.Errorf("read whether the answer of event %s names role %s: %w", eventID, role, err)
	}
	if !named {
		return "", nil
	}
	return target, nil
}

func envelopeRole(item contracts.Envelope) string {
	if role, onLane := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix); onLane {
		return role
	}
	return item.Role
}

// ProjectedSummary is the payload summary of item once its event reads as projected, and empty where item keeps
// its own. The envelope of a document's event names the document's slug in its summary alone.
func ProjectedSummary(item contracts.Envelope, event, projected model.Event) (string, error) {
	for _, carried := range [...]*model.Event{&event, &projected} {
		encoded, err := json.Marshal(carried.Payload)
		if err != nil {
			return "", err
		}
		if err := json.Unmarshal(encoded, &carried.Payload); err != nil {
			return "", err
		}
	}
	slug := payloadString(event.Payload, "artifact_slug")
	if slug == "" {
		owner, _, _ := strings.Cut(item.PayloadSummary, " ")
		if named, found := strings.CutPrefix(owner, event.Project+"/"); found {
			slug = named
		}
	}
	summary := payloadSummary(projected, slug)
	if summary == payloadSummary(event, slug) {
		return "", nil
	}
	return summary, nil
}

// envelopeTarget is what the post behind item is addressed to. An event is addressed to nobody: it reaches a
// session through its issue, whoever wrote it, but for a role that an answer names (roleThatAnswerNames).
func envelopeTarget(table string, item contracts.Envelope, sessionID string) string {
	if table != "comments" && table != "messages" {
		return ""
	}
	if role := envelopeRole(item); role != "" {
		return "role:" + role
	}
	return "session:" + sessionID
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
	if post, ok := envoybus.ParseDispatchPostEventID(item.SourceEventID); ok {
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
	required, actor, err := receivingCredential(ctx, deps, sessionID)
	if err != nil || !required {
		return !required && err == nil, err
	}
	var allowed bool
	err = deps.lanes.statement(func() error {
		var err error
		allowed, err = deps.RecipientMayReadEnvelope(ctx, deps.Store.Pool, actor, item)
		return err
	})
	return allowed, err
}

// receivingCredential is what the current registration of a session authenticated with, read only while a recipient
// check is required.
func receivingCredential(ctx context.Context, deps Deps, sessionID string) (required bool, actor model.Actor, err error) {
	actor = model.Actor{Kind: "session", ID: sessionID}
	err = deps.lanes.statement(func() error {
		var err error
		required, err = deps.recipientAccessRequired(ctx, deps.Store.Pool)
		return err
	})
	if err != nil || !required || sessionID == "" || deps.RecipientCredential == nil {
		return required, actor, err
	}
	actor, err = deps.RecipientCredential(ctx, sessionID)
	return required, actor, err
}

// answerMayReach judges the copy of an answer for a session that nothing but the answer's text names: its writer may
// see the session, and the session may read the event. An undecided copy goes out, as in recipientDestination.
func answerMayReach(ctx context.Context, deps Deps, event model.Event, sessionID string) (bool, error) {
	required, actor, err := receivingCredential(ctx, deps, sessionID)
	if err != nil || !required {
		return !required && err == nil, err
	}
	target := "session:" + sessionID
	mayRead := func(target string) (allowed bool, err error) {
		err = deps.lanes.statement(func() error {
			var err error
			allowed, err = deps.RecipientMayReadStored(ctx, deps.Store.Pool, actor, "events", strconv.FormatInt(event.ID, 10), target)
			return err
		})
		return allowed, err
	}
	allowed, err := mayRead(target)
	if errors.Is(err, envoybus.ErrItemUndecided) {
		return true, nil
	}
	if err != nil || allowed {
		return allowed, err
	}
	var tokenGone bool
	if err := deps.lanes.statement(func() error {
		return deps.Store.Pool.QueryRow(ctx, `
			select coalesce(e.writer_project, '') = '' and coalesce(e.actor->'act' ? 'token_id', false) and not exists (
				select from agent_tokens token where token.id::text = e.actor->'act'->>'token_id' and token.revoked_at is null)
			from events e where e.id = $1
		`, event.ID).Scan(&tokenGone)
	}); err != nil {
		return false, err
	}
	reason := "its writer may not see the session"
	if tokenGone {
		reason = "the token that wrote it is revoked or gone"
	} else if actor.Credential != nil {
		reads, err := mayRead("")
		if err != nil {
			return false, err
		}
		if !reads {
			reason = "the session may not read it"
		}
	}
	slog.Info("dispatch outbox: an answer does not reach a session that it names",
		"event_id", event.ID, "ask", payloadString(event.Payload, "id"), "target", target, "reason", reason)
	return false, nil
}

// recipientDestination judges a copy for the one session that it goes to. A copy that nobody can judge yet goes out all the
// same, on the session's own subject or to the role's kept lane: the listener judges it again there and keeps it for as long
// as it is undecided. Were it an error, the event would hold back the later ones of its chain.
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
	undecided := errors.Is(err, envoybus.ErrItemUndecided)
	if undecided && forward == nil {
		return true, nil
	}
	if err != nil && !undecided || allowed || forward == nil {
		return allowed, err
	}
	role, roleTopic := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix)
	if !roleTopic || role == "" {
		return false, err
	}
	var event struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
		return false, fmt.Errorf("decode withheld role event: %w", err)
	}
	if event.Type == model.ControllerFeedEventType {
		forward.heldState, forward.err = heldControllerIneligible, errControllerIneligible
	} else {
		forward.keptFor = role
	}
	return true, nil
}

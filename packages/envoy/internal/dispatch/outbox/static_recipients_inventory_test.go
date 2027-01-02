package outbox

import (
	"encoding/json"
	"fmt"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/recipients/recipientstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type typeArm struct{ eventType, arm string }

// The API's tests drive each case of recipientstest.Rows with the recipients that it must record, so
// an arm with no case there has no test of whom it tells.
func TestEveryArmAnEventTypeTakesHasItsCase(t *testing.T) {
	t.Parallel()
	broker := events.NewBroker()
	taken := map[typeArm]string{}
	for _, eventType := range contracts.DispatchEventTypes {
		for _, actor := range []struct {
			name  string
			actor model.Actor
		}{
			{"a person's", model.Actor{Kind: "user", ID: "alice"}},
			{"an agent's", model.Actor{Kind: "session", ID: "probe-actor"}},
		} {
			for _, variant := range declaredVariants(t, eventType) {
				event := model.Event{ID: 1, IssueKey: new("T-1"), Project: "TT", Type: eventType, Actor: actor.actor, Payload: variant.payload}
				event.Notify = broker.Notify(event)
				walked := fmt.Sprintf("%s %s with %s", actor.name, eventType, variant.name)
				admitted := admittedArms(t, event)
				for arm := range admitted {
					taken[typeArm{eventType, arm}] = walked
				}
				if want := event.Notify && !targetedMessage(event) && eventType != model.ControllerFeedEventType; admitted["1"] != want {
					t.Errorf("%s (notifies: %t) takes the route arm: %t, want %t", walked, event.Notify, admitted["1"], want)
				}
			}
		}
	}
	listed := map[typeArm]string{}
	for _, row := range recipientstest.Rows {
		if row.Route != "" {
			listed[typeArm{row.Type, row.Route}] = row.Case
		}
	}
	for pair, walked := range taken {
		if _, ok := listed[pair]; !ok && pair.arm != "1" {
			t.Errorf("%s takes arm %s, which recipientstest.Rows does not list for %s", walked, pair.arm, pair.eventType)
		}
	}
	for pair, name := range listed {
		if _, ok := taken[pair]; !ok {
			t.Errorf("recipientstest.Rows lists %q, arm %s, which no %s of the walk takes", name, pair.arm, pair.eventType)
		}
	}
}

type namedPayload struct {
	name    string
	payload any
}

func declaredPayload(t *testing.T, eventType string, payload any) (any, error) {
	t.Helper()
	members, ok := payload.(map[string]any)
	if !ok {
		return payload, nil
	}
	raw, err := json.Marshal(members)
	if err != nil {
		t.Fatalf("encode the members of a %s: %v", eventType, err)
	}
	stored, err := model.DecodeEventPayload(eventType, raw)
	if err != nil {
		return nil, fmt.Errorf("the members %s of a %s: %w", raw, eventType, err)
	}
	return model.DecodedEventPayload(model.Event{Type: eventType, Payload: stored}), nil
}

// declaredVariants are payloads that between them hold each key an arm reads, as far as eventType
// decodes them.
func declaredVariants(t *testing.T, eventType string) []namedPayload {
	t.Helper()
	const (
		id       = "00000000-0000-0000-0000-00000000e001"
		thread   = "00000000-0000-0000-0000-00000000e002"
		document = "00000000-0000-0000-0000-00000000e003"
		message  = "00000000-0000-0000-0000-00000000e004"
		ask      = "00000000-0000-0000-0000-00000000e005"
	)
	with := func(key string, value any) map[string]any { return map[string]any{"id": id, key: value} }
	var declared []namedPayload
	for _, variant := range []namedPayload{
		{"no key a route reads", map[string]any{"id": id}},
		{"ask_id", with("ask_id", ask)},
		{"reply_to", with("reply_to", thread)},
		{"anchor.artifact_id", with("anchor", map[string]any{"artifact_id": document})},
		{"in_reply_to", with("in_reply_to", message)},
		{"session_id", with("session_id", "probe-named-session")},
		{"check-in sessions", map[string]any{
			"check_in_id": id, "thread_id": thread, "session_id": "probe-current-session",
			"previous_session_id": "probe-previous-session", "state": "active", "change": "agent",
		}},
		{"named_targets", with("named_targets", []any{"session:probe-answer-party", "role:probe-role"})},
		{"previous_claim", with("previous_claim", map[string]any{"actor": map[string]any{"kind": "session", "id": "probe-previous-claimant"}})},
		{"artifact_id", with("artifact_id", document)},
		{"target", with("target", "session:probe-target")},
		{"quiet", with("quiet", true)},
		{"under", with("under", "dispatch://T-1")},
		{"under and asked_of", map[string]any{"id": id, "under": "dispatch://T-1", "asked_of": "bob"}},
		{"nodes a person changed", map[string]any{
			"by_person": true,
			"nodes":     []any{map[string]any{"author": map[string]any{"kind": "session", "id": "probe-node-author"}}},
		}},
	} {
		if payload, err := declaredPayload(t, eventType, variant.payload); err == nil {
			declared = append(declared, namedPayload{variant.name, payload})
		}
	}
	return declared
}

func admittedArms(t *testing.T, event model.Event) map[string]bool {
	t.Helper()
	raw, err := json.Marshal(event.Payload)
	if err != nil {
		t.Fatalf("encode the %s's payload: %v", event.Type, err)
	}
	payload, err := recipients.DecodePayload(raw)
	if err != nil {
		t.Fatalf("decode the %s's payload %s: %v", event.Type, raw, err)
	}
	bound := 0
	bind := func(any) string {
		bound++
		return "$" + strconv.Itoa(bound)
	}
	arms, err := recipients.Arms(recipients.Event{
		Type: event.Type, Notify: event.Notify, ActorKind: event.Actor.Kind, ActorID: event.Actor.ID,
		IssueKey: event.IssueKey, ArtifactID: event.ArtifactID, Payload: payload,
	}, events.StaticRecipientsRules, bind)
	if err != nil {
		t.Fatalf("the arms of the %s: %v", event.Type, err)
	}
	routes := map[string]bool{}
	for _, arm := range arms {
		routes[arm.Route] = true
	}
	return routes
}

type recipientKey struct{ kind, addressee string }

func (k recipientKey) String() string { return k.kind + " " + k.addressee }

func insertPendingMentionIntent(t *testing.T, database *store.Store, event model.Event, comment, sessionID string) {
	t.Helper()
	target := "session:" + sessionID
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, dedupe_id)
		values ('comment', $1, $2, 1, $3, 'issue:' || $4, $5, $6, 'mention', 'steer', $7)
	`, comment, target, event.ID, *event.IssueKey, event.Seq, sessionID,
		model.CommentMentionIdempotencyKey(comment, target, "steer", 1)); err != nil {
		t.Fatalf("write the pending intent of event %d's mention of %s: %v", event.ID, sessionID, err)
	}
}

// writeEvent writes event as the server does, with its recipients as the store names them now.
func writeEvent(t *testing.T, database *store.Store, event model.Event) model.Event {
	t.Helper()
	declared, err := declaredPayload(t, event.Type, event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	event.Payload = declared
	return appendEvent(t, database, events.NewBroker(), event)
}

// insertUnmarkedEvent writes event with no recipients, for a test that gives it its own rows.
func insertUnmarkedEvent(t *testing.T, database *store.Store, event model.Event) model.Event {
	t.Helper()
	declared, err := declaredPayload(t, event.Type, event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	event.Payload = declared
	event.Notify = events.NewBroker().Notify(event)
	actor, err := json.Marshal(event.Actor)
	if err != nil {
		t.Fatalf("encode the %s's actor: %v", event.Type, err)
	}
	payload, err := json.Marshal(event.Payload)
	if err != nil {
		t.Fatalf("encode the %s's payload: %v", event.Type, err)
	}
	if err := database.Pool.QueryRow(t.Context(), `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, (select last_seq + 1 from issues where key = $1), $2, $3, $4, $5)
			returning id, seq, created_at
		), owner as (
			update issues set last_seq = appended.seq from appended where issues.key = $1
		)
		select id, seq, created_at from appended
	`, *event.IssueKey, event.Type, actor, payload, event.Notify).Scan(&event.ID, &event.Seq, &event.CreatedAt); err != nil {
		t.Fatalf("insert the %s on %s: %v", event.Type, *event.IssueKey, err)
	}
	return event
}

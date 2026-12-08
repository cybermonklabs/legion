package outbox

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func decodeEnvelopeEvent(t *testing.T, item contracts.Envelope) (int64, map[string]json.RawMessage) {
	t.Helper()
	var event map[string]json.RawMessage
	if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
		t.Fatalf("decode envelope event %s: %v", item.Payload, err)
	}
	var id int64
	if err := json.Unmarshal(event["id"], &id); err != nil {
		t.Fatalf("decode event id of %s: %v", item.Payload, err)
	}
	return id, event
}

func assertPublishedIssueList(t *testing.T, what string, event map[string]json.RawMessage, want *model.EventIssueList) {
	t.Helper()
	raw, carried := event["issue_list"]
	if want == nil {
		if carried {
			t.Errorf("%s carries issue_list %s, want no such member", what, raw)
		}
		return
	}
	if !carried {
		t.Errorf("%s has no issue_list, want %+v", what, *want)
		return
	}
	var rawMembers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawMembers); err != nil {
		t.Fatalf("%s invalid issue_list %s: %v", what, raw, err)
	}
	_, hasPriority := rawMembers["resolved_priority"]
	wantPriority := len(want.ResolvedPriority) > 0
	if hasPriority != wantPriority {
		t.Errorf("%s resolved_priority present=%t (%s), want %t", what, hasPriority, raw, wantPriority)
	}
	var got model.EventIssueList
	if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(&got, want) {
		t.Errorf("%s issue_list=%s, want %+v", what, raw, *want)
	}
}

func appendPendingPriorityEvent(t *testing.T, database *store.Store, broker *events.Broker, event model.Event) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)
	var appended model.Event
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		batch.MarkResolvedPriorityPending()
		return broker.QueueAppend(batch, event, func(written model.Event) { appended = written })
	}); err != nil {
		t.Fatalf("append marked event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit marked event: %v", err)
	}
	return appended
}

// TestIssueListSnapshotSurvivesPublicationAndFallback exercises normal batch publication,
// fallback publication, stand-in envelope generation, and legacy NULL issue_list rows, asserting
// that each published envelope carries the immutable event-time snapshot stored at append time.
func TestIssueListSnapshotSurvivesPublicationAndFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("normal batch publication and stand-in envelope preserve event-time snapshot", func(t *testing.T) {
		database := storetest.Open(t)
		broker := events.NewBroker()
		seedIssue(t, database, "T-1", nil)
		if _, err := database.Pool.Exec(ctx, `
			update issues set status = 'todo', labels = '{ready}', assignee = 'bob', priority = 2 where key = 'T-1';
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('T-2', 'TT', 2, 'No priority issue', '{"kind":"user","id":"alice"}', 'V');
		`); err != nil {
			t.Fatalf("seed issues: %v", err)
		}

		// Legacy event written without issue_list (NULL column).
		var legacyID int64
		if err := database.Pool.QueryRow(ctx, `
			with appended as (
				insert into events (issue_key, seq, type, actor, payload, notify)
				select key, last_seq + 1, 'issue.deployed', '{"kind":"system","id":"delivery-timeline"}',
					'{"repo":"acme/widgets","number":500}', false
				from issues where key = 'T-1'
				returning id, seq
			), moved as (
				update issues set last_seq = appended.seq from appended where issues.key = 'T-1'
			)
			select id from appended
		`).Scan(&legacyID); err != nil {
			t.Fatalf("insert legacy event: %v", err)
		}

		// Reuse TestRunPublishesAskAnswerEnvelope's fixture shape for normal batch publication.
		askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Ship this change?")
		knownNumeric := appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"),
			Type:     "ask.answered",
			Actor:    model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Ask{
				ID:       askID,
				IssueKey: new("T-1"),
				Question: "Ship this change?",
				Urgency:  "blocking",
				State:    "answered",
				Answer:   &model.AskAnswer{User: "alice", Selected: []string{"Ship"}},
			},
		})
		pendingPriority := appendPendingPriorityEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"),
			Type:     "issue.updated",
			Actor:    model.Actor{Kind: "user", ID: "alice"},
			Payload:  map[string]any{"key": "T-1", "changed": []string{"priority"}},
		})
		knownNull := appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-2"),
			Type:     "comment.created",
			Actor:    model.Actor{Kind: "user", ID: "alice"},
			Payload:  map[string]any{"id": "c-null", "body": "Null priority."},
		})

		// Mutate T-1 AFTER appending and BEFORE outbox publication to prove stored snapshot immutability.
		if _, err := database.Pool.Exec(ctx, `
			update issues set status = 'done', labels = '{changed}', assignee = null, priority = 0 where key = 'T-1'
		`); err != nil {
			t.Fatalf("mutate T-1 before publication: %v", err)
		}

		wantNumeric := &model.EventIssueList{Status: "todo", Labels: []string{"ready"}, Assignee: new("bob"), Parent: model.KnownParent(nil), ResolvedPriority: json.RawMessage("2"), Ancestors: []string{}}
		wantPending := &model.EventIssueList{Status: "todo", Labels: []string{"ready"}, Assignee: new("bob"), Parent: model.KnownParent(nil)}
		wantNull := &model.EventIssueList{Status: "triage", Labels: []string{}, Assignee: nil, Parent: model.KnownParent(nil), ResolvedPriority: json.RawMessage("null"), Ancestors: []string{}}

		publisher := &recordingPublisher{}
		stop := run(t, database, publisher, broker)
		defer stop()
		waitFor(t, "all four events published", func() bool {
			return publishedAt(t, database, legacyID) != nil &&
				publishedAt(t, database, knownNumeric.ID) != nil &&
				publishedAt(t, database, pendingPriority.ID) != nil &&
				publishedAt(t, database, knownNull.ID) != nil
		})

		publishedByID := map[int64]contracts.Envelope{}
		for _, item := range publisher.all() {
			id, _ := decodeEnvelopeEvent(t, item)
			if _, exists := publishedByID[id]; !exists {
				publishedByID[id] = item
			}
		}
		for _, check := range []struct {
			name string
			id   int64
			want *model.EventIssueList
		}{
			{"legacy event", legacyID, nil},
			{"ask.answered with stored numeric priority", knownNumeric.ID, wantNumeric},
			{"pending priority event with absent priority", pendingPriority.ID, wantPending},
			{"comment with stored null priority", knownNull.ID, wantNull},
		} {
			item, ok := publishedByID[check.id]
			if !ok {
				t.Fatalf("outbox published no envelope for %s (id %d)", check.name, check.id)
			}
			_, event := decodeEnvelopeEvent(t, item)
			assertPublishedIssueList(t, check.name, event, check.want)
		}

		// standInEnvelope strips only payload and preserves issue_list on the envelope.
		standIn := standInEnvelope(publishedByID[knownNumeric.ID])
		_, standInEvent := decodeEnvelopeEvent(t, standIn)
		assertPublishedIssueList(t, "stand-in envelope", standInEvent, wantNumeric)

		// loadFallbackEvents also reads legacy NULL rows as nil IssueList.
		loaded, err := loadFallbackEvents(ctx, Deps{Store: database}, []fallbackCopy{{eventID: legacyID}, {eventID: knownNumeric.ID}})
		if err != nil {
			t.Fatalf("loadFallbackEvents: %v", err)
		}
		legacy, ok := loaded[legacyID]
		if !ok {
			t.Fatalf("loadFallbackEvents omitted legacy row %d", legacyID)
		}
		if legacy.event.IssueList != nil {
			t.Errorf("loadFallbackEvents legacy row = %+v, want nil", legacy.event.IssueList)
		}
		if !reflect.DeepEqual(loaded[knownNumeric.ID].event.IssueList, wantNumeric) {
			t.Errorf("loadFallbackEvents known row = %+v, want %+v", loaded[knownNumeric.ID].event.IssueList, wantNumeric)
		}
	})

	t.Run("fallback publication preserves stored event-time snapshot after later issue edit", func(t *testing.T) {
		txCtx := store.WithTransactionTracking(ctx)
		database := storetest.Open(t)
		publisher := &recordingPublisher{}
		deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
		// Seed T-1 with known list fields, then append the held fallback comment on T-1.
		route := "session:s1"
		seedIssue(t, database, "T-1", &route)
		if _, err := database.Pool.Exec(ctx, `
			update issues set status = 'todo', labels = '{ready}', assignee = 'bob', priority = 1 where key = 'T-1'
		`); err != nil {
			t.Fatalf("set T-1 fields before fallback comment: %v", err)
		}
		alice := model.Actor{Kind: "user", ID: "alice"}
		commentID := seedComment(t, database, "T-1", alice, "@s1 check fallback snapshot", nil)
		appended := appendEvent(t, database, deps.Broker, model.Event{
			IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
			Payload: model.CommentEventPayload{
				Comment: model.Comment{
					ID: commentID, IssueKey: new("T-1"), Body: "@s1 check fallback snapshot", Mentions: mentionOf("s1"),
				},
				SuppressRoute: true, SuppressedRoute: route, SuppressedRouteSessionID: new("s1"),
			},
		})
		seedMentionDelivery(t, database, commentID, "s1", "resumed")
		holding(t, deps).scan(txCtx, unfenced{})
		if _, err := database.Pool.Exec(ctx, `update comment_deliveries set state = 'failed' where comment_id = $1`, commentID); err != nil {
			t.Fatalf("fail mention delivery: %v", err)
		}

		// Mutate T-1 BEFORE the fallback pass runs; fallback must publish the original event-time snapshot.
		if _, err := database.Pool.Exec(ctx, `
			update issues set status = 'in_progress', labels = '{after}', assignee = 'carol', priority = 3 where key = 'T-1'
		`); err != nil {
			t.Fatalf("mutate T-1 before fallback pass: %v", err)
		}

		_, failed, _ := bareOutbox(deps, holdingProcess(t, database)).publishFallbackCopies(txCtx, unfenced{})
		if failed {
			t.Fatalf("fallback pass claim failed")
		}
		want := &model.EventIssueList{Status: "todo", Labels: []string{"ready"}, Assignee: new("bob"), Parent: model.KnownParent(nil), ResolvedPriority: json.RawMessage("1"), Ancestors: []string{}}
		foundFallback := false
		for _, item := range publisher.all() {
			if item.Topic != "notifications.agent.s1" {
				continue
			}
			id, event := decodeEnvelopeEvent(t, item)
			if id != appended.ID {
				continue
			}
			foundFallback = true
			assertPublishedIssueList(t, "fallback published envelope", event, want)
		}
		if !foundFallback {
			t.Fatalf("fallback pass published no envelope for event %d on notifications.agent.s1 (got %v)", appended.ID, topicsOf(publisher.all()))
		}
	})
}

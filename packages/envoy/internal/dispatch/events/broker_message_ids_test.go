package events

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestEveryAppendedOutboxEventStoresItsOwnPrivateMessageIDValue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifact := seedEventOwners(t, database)
	ctx := context.Background()
	broker := NewBroker()
	planned := []model.Event{
		issueUpdated("PP-1"),
		{IssueKey: new("PP-1"), Type: "issue.updated", Actor: model.Actor{Kind: "session", ID: "writer"}, Payload: map[string]any{}},
		{ArtifactID: &artifact, Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{}},
		{ProjectKey: new("PP"), Type: "project.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{}},
		{Type: model.StepRecordedEventType, Actor: model.Actor{Kind: "session", ID: "writer"}, Payload: model.StepRecordedEventPayload{StepRecord: model.StepRecord{Issue: "PP-1"}}},
		{Type: model.PlanRecordedEventType, Actor: model.Actor{Kind: "session", ID: "writer"}, Payload: model.PlanRecordedEventPayload{PlanRecord: model.PlanRecord{Issue: "PP-1"}}},
		{Type: "message.withdrawn", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.MessageWithdrawnEventPayload{
			MessageID: "withdrawn", Attempt: 1, SessionID: "writer", Target: "session:recipient", TurnID: "turn",
		}},
		{Type: "priority.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.PriorityEventPayload{ID: "ship-the-daemon", Change: model.PriorityCreated}},
	}
	written := []model.Event{appendEvent(t, database, broker, planned[0])}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := broker.LockOwners(ctx, tx, planned[1:]...); err != nil {
		t.Fatal(err)
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for _, event := range planned[1:] {
			if err := broker.QueueAppend(batch, event, func(appended model.Event) { written = append(written, appended) }); err != nil {
				return err
			}
		}
		return broker.QueueAppendWithLogins(batch, model.Event{
			IssueKey: new("PP-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.IssueEventPayload{Issue: model.Issue{Key: "PP-1"}},
		}, IssueLoginsOf("PP-1", "alice"), func(appended model.Event) { written = append(written, appended) })
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if len(written) != len(planned)+1 {
		t.Fatalf("appended %d events, want %d", len(written), len(planned)+1)
	}
	values := make(map[string]bool)
	for _, event := range written {
		var value *string
		var form *int16
		var unpublished bool
		if err := database.Pool.QueryRow(ctx, `
			select m.message_id_value::text, m.message_id_form, e.published_at is null
			from events e left join event_message_ids m on m.event_id = e.id where e.id = $1
		`, event.ID).Scan(&value, &form, &unpublished); err != nil {
			t.Fatalf("read event %d's private message ID metadata: %v", event.ID, err)
		}
		if value == nil || *value == "00000000-0000-0000-0000-000000000000" {
			t.Fatalf("event %d (%s, notify=%t) has no generated value", event.ID, event.Type, event.Notify)
		}
		if values[*value] {
			t.Fatalf("event %d reused another event's private message ID value", event.ID)
		}
		values[*value] = true
		if wantUnpublished := event.Type != "message.withdrawn"; form != nil || unpublished != wantUnpublished {
			t.Errorf("event %d appended with form %v, unpublished %t; want unset form and unpublished %t", event.ID, form, unpublished, wantUnpublished)
		}
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), *value) || strings.Contains(string(encoded), "message_id_value") {
			t.Errorf("event %d exposes private message ID metadata in its JSON: %s", event.ID, encoded)
		}
	}
}

func TestACompanionInsertFailureCommitsNoEvent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	broker := NewBroker()
	const rejectingConstraint = "event_message_ids_test_reject"
	if _, err := database.Pool.Exec(ctx, `alter table event_message_ids add constraint `+rejectingConstraint+` check (false)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := database.Pool.Exec(context.WithoutCancel(ctx), `alter table event_message_ids drop constraint if exists `+rejectingConstraint); err != nil {
			t.Errorf("remove the rejecting companion constraint: %v", err)
		}
	})
	appendIn := func(tx pgx.Tx) (model.Event, error) {
		t.Helper()
		var written model.Event
		err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			return broker.QueueAppendWithLogins(batch, model.Event{
				IssueKey: new("PP-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "companion-atomicity"},
				Payload: model.IssueEventPayload{Issue: model.Issue{Key: "PP-1"}},
			}, IssueLoginsOf("PP-1", "alice"), func(event model.Event) { written = event })
		})
		return written, err
	}
	requireNothingCommitted := func() {
		t.Helper()
		read, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer read.Rollback(ctx)
		var events, companions, lastSeq int
		if err := read.QueryRow(ctx, `
			select (select count(*) from events where actor->>'id' = 'companion-atomicity'),
				(select count(*) from event_message_ids),
				(select last_seq from issues where key = 'PP-1')
		`).Scan(&events, &companions, &lastSeq); err != nil {
			t.Fatal(err)
		}
		if events != 0 || companions != 0 || lastSeq != 0 {
			t.Errorf("committed events = %d, companions = %d, owner sequence = %d; want all zero", events, companions, lastSeq)
		}
	}
	failed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer failed.Rollback(ctx)
	_, appendErr := appendIn(failed)
	state := store.ReadSQLState(appendErr)
	if !state.Is("23514") || state.PgError().ConstraintName != rejectingConstraint {
		t.Errorf("append error = %v, want SQLSTATE 23514 from %s", appendErr, rejectingConstraint)
	}
	t.Logf("forced companion insert error: %v", appendErr)
	if err := failed.Commit(ctx); err == nil {
		t.Error("commit after the rejected companion insert succeeded")
	}
	requireNothingCommitted()
	if _, err := database.Pool.Exec(ctx, `alter table event_message_ids drop constraint `+rejectingConstraint); err != nil {
		t.Fatal(err)
	}
	rolledBack, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rolledBack.Rollback(ctx)
	written, err := appendIn(rolledBack)
	if err != nil {
		t.Fatalf("append before caller rollback: %v", err)
	}
	var complete bool
	if err := rolledBack.QueryRow(ctx, `
		select exists (select from events e join event_message_ids m on m.event_id = e.id
			where e.id = $1 and m.message_id_value is not null and m.message_id_form is null)
	`, written.ID).Scan(&complete); err != nil || !complete {
		t.Fatalf("successful uncommitted append has event and companion = %t, error %v", complete, err)
	}
	requireNothingCommitted()
	if err := rolledBack.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireNothingCommitted()
}

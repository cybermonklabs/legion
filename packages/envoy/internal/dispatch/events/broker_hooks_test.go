//go:build testhooks

package events

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPublishDisconnectsOverflowedSubscriber(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	stream, cancel := broker.Subscribe()
	defer cancel()

	for sequence := 1; sequence <= 65; sequence++ {
		broker.Publish(model.Event{Seq: sequence})
	}
	if count := broker.stream.SubscriberCount(); count != 0 {
		t.Fatalf("subscriber count after overflow = %d, want 0", count)
	}
	for sequence := 1; sequence <= 64; sequence++ {
		event, ok := <-stream
		if !ok || event.Seq != sequence {
			t.Fatalf("event %d = %#v (open=%t), want ordered buffered event", sequence, event, ok)
		}
	}
	if _, ok := <-stream; ok {
		t.Fatal("overflowed subscriber remained open")
	}
}

func TestAnAppendReachesAFollowerWhateverItsWriterMayRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	const root, follower = "00000000-0000-4000-8000-000000007371", "session-that-only-follows"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into comments (id, issue_key, author, body) values ('`+root+`', 'PP-1', '{"kind":"user","id":"alice"}', 'Ship it on Friday?');
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('comment', '`+root+`', 'followed_by', 'session', '`+follower+`', now(), '{"kind":"user","id":"alice"}', 0)`); err != nil {
		t.Fatalf("seed a comment that an agent follows: %v", err)
	}
	requests := storetest.Request(t, database).Pool
	ctx := store.WithOwnerRules(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true}), "POST /comments", []ownerrule.Rule{store.OwnerLogsWrites})
	requireReached := func(when, reply string) {
		t.Helper()
		var event model.Event
		if err := pgx.BeginFunc(ctx, requests, func(tx pgx.Tx) (err error) {
			event, err = NewBroker().Append(ctx, tx, model.Event{
				IssueKey: new("PP-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.CommentEventPayload{Comment: model.Comment{ID: reply, Body: "Friday works.", ReplyTo: new(root)}},
			})
			return err
		}); err != nil {
			t.Errorf("%s, append a reply: %v", when, err)
			return
		}
		recorded, _ := readStaticIntents(t, database.Pool, event.ID, when)
		if !slices.ContainsFunc(recorded, func(row staticIntent) bool {
			return row.kind == model.RecipientKindSession && row.addressee == follower
		}) {
			t.Errorf("%s, the reply's event records %+v, want the follower %s among them", when, recorded, follower)
		}
	}
	requireReached("while the writer reads every link", "00000000-0000-4000-8000-000000007372")
	storetest.HideFromRequests(t, database, "graph_tuples", "kind = 'followed_by' and from_kind = 'comment'")
	requireReached("while the follower's link is hidden from the writer", "00000000-0000-4000-8000-000000007373")
	if _, err := database.Pool.Exec(t.Context(), `revoke all on public.event_recipients from `+store.RequestRole); err != nil {
		t.Fatalf("take every right on the recipients from requests: %v", err)
	}
	requireReached("while requests have no right on the recipients", "00000000-0000-4000-8000-000000007374")
}

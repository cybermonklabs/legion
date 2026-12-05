package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// TestTheV2MarksStateTheTuplesTheV1RoutesState: a thread read mark, a dismissal and an ask snooze,
// written in one request through PATCH /api/v2/me/marks, are each the tuple from the person that
// the mark's /api/v1 route states (TestEveryReadStateWriteIsATupleFromThePerson): a read_through
// to the read thread's root, a dismissed and a read_through to the dismissed thread's root, and a
// snoozed to the ask, each at the moment its row holds. Each is caused by the event its own step
// appended in the request's one transaction (writeMarksIn, commitInboxMarks), so it landed with
// that event, and under neither another step's event nor none.
func TestTheV2MarksStateTheTuplesTheV1RoutesState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "VMARK", "Marks under /api/v2", "A spec")
	ask := createPersonAsk(t, handler, issue.Key, "bob", "Should we ship?")
	read := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Ship on Friday?"}, "alice")
	reply := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Friday works.", "reply_to": read.ID}, "bob")
	dismissed := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Is the copy final?"}, "alice")
	createThreadComment(t, handler, issue.Key, map[string]any{"body": "Nearly.", "reply_to": dismissed.ID}, "bob")
	// The dismissal is written under the thread's version as alice's row holds it, and the events
	// the request appends are those after the newest one before it.
	var version, before int64
	if err := database.Pool.QueryRow(ctx, `
		select (select version from user_threads where login = 'alice' and thread_id = $1::uuid),
		       (select coalesce(max(id), 0) from events)
	`, dismissed.ID).Scan(&version, &before); err != nil {
		t.Fatalf("read alice's version of the thread she dismisses and the newest event: %v", err)
	}

	until := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	marked := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
		{"kind": "thread", "id": read.ID, "read_through": reply.CreatedAt.UTC().Format(time.RFC3339Nano)},
		{"kind": "thread", "id": dismissed.ID, "dismissed": true, "version": version},
		{"kind": "ask", "id": ask.ID, "snoozed_until": until.Format(time.RFC3339)},
	}}, "alice")
	if marked.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v2/me/marks: status=%d body=%s", marked.Code, marked.Body.String())
	}
	if updated := decodeBody[markUpdatesV2](t, marked).Updated; updated != 3 {
		t.Fatalf("PATCH /api/v2/me/marks changed %d marks, want the read mark, the dismissal and the snooze", updated)
	}

	// appended is the one event naming alice that the request appended and where matches, $2 on
	// binding args.
	appended := func(what, where string, args ...any) int64 {
		t.Helper()
		var event, count int64
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(min(id), 0), count(*) from events
			where id > $1 and payload->>'login' = 'alice' and `+where,
			append([]any{before}, args...)...).Scan(&event, &count); err != nil || count != 1 {
			t.Fatalf("the request appended %d events of %s (err %v), want one", count, what, err)
		}
		return event
	}
	// The read mark's event names its thread; the dismissal's, one for the project, names none.
	readEvent := appended("the read mark", `type = 'user_thread_state.updated' and payload->>'thread_id' = $2`, read.ID)
	dismissEvent := appended("the dismissal", `type = 'user_thread_state.updated' and payload->>'thread_id' is null`)
	snoozeEvent := appended("the snooze", `type = 'user_state.updated'`)

	t.Run("the read mark is a read_through to its thread's root under its own event", func(t *testing.T) {
		requireMarkMatchesRow(t, database, graphstore.TupleReadThrough, graphstore.KindComment+":"+read.ID, readEvent,
			threadRowMark(t, database, "read_through", read.ID))
	})
	t.Run("the dismissal is a dismissed and a read_through to its thread's root under its own event", func(t *testing.T) {
		node := graphstore.KindComment + ":" + dismissed.ID
		requireMarkMatchesRow(t, database, graphstore.TupleDismissed, node, dismissEvent, threadRowMark(t, database, "dismissed_at", dismissed.ID))
		// Dismissing marks the thread read, so the dismissal states the read mark the row holds.
		requireMarkMatchesRow(t, database, graphstore.TupleReadThrough, node, dismissEvent, threadRowMark(t, database, "read_through", dismissed.ID))
	})
	t.Run("the snooze is a snoozed to the ask at its snoozed_until under its own event", func(t *testing.T) {
		stored := storedMarks(t, database, `select snoozed_until, tuples_stored_at from user_ask_snooze where login = 'alice' and ask_id = $1::uuid`, ask.ID)
		requireMarkMatchesRow(t, database, graphstore.TupleSnoozed, graphstore.KindAsk+":"+ask.ID, snoozeEvent, stored)
		if !stored.Equal(until) {
			t.Errorf("the snooze is stored at %s, want snoozed_until %s, the moment its tuple carries", stored, until)
		}
	})
}

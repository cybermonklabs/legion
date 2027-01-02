package outbox

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnEventIsAppendedSentAndDeletedWithoutAMark(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("session:session-route"))
	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
	instance := holding(t, deps).instance
	comment := func() int64 {
		t.Helper()
		return appendEvent(t, database, deps.Broker, model.Event{
			IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: uuid.NewString(), Body: "The route reads this."}},
		}).ID
	}
	run := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	require := func(when string, event int64, want ...storetest.RecipientRow) {
		t.Helper()
		var marks int
		if err := database.Pool.QueryRow(ctx, `select count(*) from event_recipients_written`).Scan(&marks); err != nil {
			t.Fatalf("count the marks %s: %v", when, err)
		}
		if marks != 0 {
			t.Errorf("%s event_recipients_written holds %d rows, want none", when, marks)
		}
		if got := storetest.ReadRecipientRows(t, database, []int64{event})[event]; !slices.Equal(got, want) {
			t.Errorf("%s event %d has the recipients %+v, want %+v", when, event, got, want)
		}
	}
	route := storetest.RecipientRow{Kind: "session", Addressee: "session-route", Reason: "route", Place: 1, PersonWords: true, AtCommit: true}

	first := comment()
	require("after the append", first, route)
	if _, err := scanBatch(ctx, deps, unfenced{}, instance); err != nil {
		t.Fatalf("send the comment: %v", err)
	}
	if row := readEventRow(t, database, first); row.publishedAt == nil {
		t.Fatalf("the batch left the comment unpublished: %+v", row)
	}
	require("after the send", first, route)
	run("delete the event", `delete from events where id = $1`, first)
	require("after the delete of its event", first)

	second := comment()
	require("after the second append", second, route)
	run("truncate the event log", `truncate events cascade`)
	require("after the truncate of the event log", second)
}

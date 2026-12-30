package outbox

import (
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func titleEvent(issue, title string) model.Event {
	return model.Event{IssueKey: &issue, Type: "issue.updated", Actor: model.Actor{Kind: "system", ID: "writer"},
		Payload: map[string]any{"changed": []string{"title"}, "title": title}}
}

// TestPrivateIssueEventsReachOnlyTheirAuthorizedReaderAfterPublishDenial refuses the publisher the
// private channel of one project's issue events, and grants it before the next try.
func TestPrivateIssueEventsReachOnlyTheirAuthorizedReaderAfterPublishDenial(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	full := natsgrant.Dispatch(recordGrantMachine)
	denied := full
	denied.PublishDeny = append(slices.Clone(full.PublishDeny), "private.BB.notifications.dispatch.issue.>")
	hub := newPrivateRecordHub(t, denied)
	public := privateRecordReceipts(t, hub.readerA, "notifications.dispatch.>", "private.AA.notifications.>")
	private := privateRecordReceipts(t, hub.readerB, "private.BB.notifications.>")
	database, broker := storetest.Open(t), events.NewBroker()
	seedRecordProjects(t, database)
	written := appendEvents(t, database, broker, titleEvent("BB-1", "private BB issue body"), titleEvent("AA-1", "public title"))
	hidden, open := written[0], written[1]
	holding(t, Deps{Store: database, Publisher: hub.publisher(t), Broker: broker}).scan(ctx, unfenced{})
	if row := readEventRow(t, database, hidden.ID); row.publishedAt != nil || row.attempts != 1 || row.nextAttempt == nil || len(row.destinations) != 0 {
		t.Fatalf("the refused private event is left as %+v, want it owed after one attempt", row)
	}
	if row := readEventRow(t, database, open.ID); row.publishedAt == nil || row.attempts != 0 {
		t.Fatalf("a refused private publish held another owner's public event: %+v", row)
	}
	for _, message := range streamMessages(t, hub.admin) {
		if sourceEventID(t, recordEnvelope(t, message.Data)) == hidden.ID {
			t.Fatalf("the refused private event reached %s", message.Subject)
		}
	}
	hub.regrant(t, full)
	if _, err := database.Pool.Exec(ctx, `update events set next_attempt_at = now() - interval '1 second' where id = $1`, hidden.ID); err != nil {
		t.Fatal(err)
	}
	holding(t, Deps{Store: database, Publisher: hub.publisher(t), Broker: broker}).scan(ctx, unfenced{})
	const publicBarrier = "notifications.dispatch.project.AA.issue_barrier"
	const privateBarrier = "private.BB.notifications.dispatch.project.BB.issue_barrier"
	for _, subject := range []string{publicBarrier, privateBarrier} {
		if err := hub.admin.Publish(subject, []byte("barrier")); err != nil {
			t.Fatal(err)
		}
	}
	flushSubscriber(t, hub.admin)
	publicMessages := readPrivateRecordBarrier(t, public, publicBarrier)
	if len(publicMessages) != 2 {
		t.Fatalf("the public reader received %d issue frames, want both forms of AA-1's event alone", len(publicMessages))
	}
	for _, message := range publicMessages {
		if sourceEventID(t, recordEnvelope(t, message.Data)) != open.ID || strings.Contains(string(message.Data), "BB") {
			t.Fatalf("the public reader received the private issue on %s: %s", message.Subject, message.Data)
		}
	}
	const want = "private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated"
	privateMessages := readPrivateRecordBarrier(t, private, privateBarrier)
	if len(privateMessages) != 1 || privateMessages[0].Subject != want {
		t.Fatalf("the private reader received %d frames, want one on %s", len(privateMessages), want)
	}
	item := recordEnvelope(t, privateMessages[0].Data)
	if sourceEventID(t, item) != hidden.ID || item.Topic != want || !strings.Contains(item.Payload, "private BB issue body") {
		t.Fatalf("the private issue event lost its identity, topic or payload: %+v", item)
	}
	if row := readEventRow(t, database, hidden.ID); row.publishedAt == nil || !slices.Equal(row.destinations, []string{want}) {
		t.Fatalf("the private event is recorded as %+v, want it published on %s alone", row, want)
	}
}

// TestPrivateIssueFastBatchAndSingleRetryKeepOneStoredIdentity sends three private events in one
// fast batch, forgets that they were sent, and sends each again alone.
func TestPrivateIssueFastBatchAndSingleRetryKeepOneStoredIdentity(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	written := appendEvents(t, scene.database, scene.broker, titleEvent("BB-1", "first"), titleEvent("BB-1", "second"), titleEvent("BB-1", "third"))
	scene.scan(t).await(t)
	calls, beforeSingles := scene.publisher.snapshot()
	if len(calls) != 1 || len(calls[0].items) != 3 || calls[0].outcome.Stored != 3 {
		t.Fatalf("private issue events did not use one three-message batch: %+v", calls)
	}
	if before := streamMessages(t, scene.conn); len(before) != 3 {
		t.Fatalf("the first batch stored %d messages, want one for each event", len(before))
	}
	if _, err := scene.database.Pool.Exec(t.Context(), `update events set published_at = null,
		next_attempt_at = null, published_destinations = '{}' where id = any($1::bigint[])`, []int64{written[0].ID, written[1].ID, written[2].ID}); err != nil {
		t.Fatal(err)
	}
	scene.outbox.deps.prior.startTurn(written[2].ID)
	scene.scan(t).await(t)
	afterCalls, afterSingles := scene.publisher.snapshot()
	if len(afterCalls) != len(calls) || len(afterSingles)-len(beforeSingles) != 3 {
		t.Fatalf("the retry was not three single sends: batches=%d singles=%d", len(afterCalls)-len(calls), len(afterSingles)-len(beforeSingles))
	}
	after := streamMessages(t, scene.conn)
	if len(after) != 3 {
		t.Fatalf("after the single retry the stream stores %d messages, want the first batch's three", len(after))
	}
	for _, message := range after {
		item := recordEnvelope(t, message.Data)
		wantID := item.EventID + ":" + strings.TrimPrefix(message.Subject, "private.BB.")
		if message.Header.Get(natsgo.MsgIdHdr) != wantID || bus.StoredMsgID(item) != wantID {
			t.Fatalf("the stored and the computed identity are %q and %q, want %q", message.Header.Get(natsgo.MsgIdHdr), bus.StoredMsgID(item), wantID)
		}
	}
}

// TestAnIssueEventRetriedAfterItsProjectsVisibilityChangesIsStoredOnceMoreOnlyForAFollowerItMissed
// leaves an event with some of its copies stored and recorded, changes the project's visibility and
// sends the event again.
func TestAnIssueEventRetriedAfterItsProjectsVisibilityChangesIsStoredOnceMoreOnlyForAFollowerItMissed(t *testing.T) {
	t.Parallel()
	const (
		legacy    = "notifications.dispatch.issue.TT-1.issue.updated"
		canonical = "notifications.dispatch.issue.TT.TT-1.issue.updated"
		private   = "private.TT." + canonical
	)
	for _, row := range []struct {
		name             string
		stored, recorded []string
		visibility       string
		want, recordedAs []string
	}{
		{"the copy with no project is recorded and the project turns private", []string{legacy}, []string{legacy}, model.ProjectPrivate,
			[]string{legacy, private}, []string{legacy, private}},
		{"the copy under the project is recorded and the project turns private", []string{canonical}, []string{canonical}, model.ProjectPrivate,
			[]string{canonical}, []string{canonical}},
		{"both public copies lost their completion and the project turns private", []string{legacy, canonical}, []string{}, model.ProjectPrivate,
			[]string{legacy, canonical}, []string{private}},
		{"the private copy is recorded and the project turns public", []string{private}, []string{private}, model.ProjectPublic,
			[]string{private}, []string{private}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newPrivateRecordScene(t)
			event := appendEvent(t, scene.database, scene.broker, titleEvent("TT-1", "retried"))
			event.Project = "TT"
			item, _, err := Envelope(event, "")
			if err != nil {
				t.Fatal(err)
			}
			for _, subject := range row.stored {
				item.Topic = subject
				if err := scene.client.PublishStoredAs(t.Context(), subject, item, bus.StoredMsgID(item)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := scene.database.Pool.Exec(t.Context(), `update events set published_destinations = $2, attempt_count = 1,
				next_attempt_at = now() - interval '1 second' where id = $1`, event.ID, row.recorded); err != nil {
				t.Fatal(err)
			}
			if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = $1 where key = 'TT'`, row.visibility); err != nil {
				t.Fatal(err)
			}
			scene.scan(t).await(t)
			var stored []string
			for _, message := range streamMessages(t, scene.conn) {
				stored = append(stored, message.Subject)
				if got, want := message.Header.Get(natsgo.MsgIdHdr), item.EventID+":"+strings.TrimPrefix(message.Subject, "private.TT."); got != want {
					t.Errorf("the copy on %s is stored under %q, want %q", message.Subject, got, want)
				}
			}
			if !slices.Equal(stored, row.want) {
				t.Fatalf("after the retry the stream holds %q, want %q", stored, row.want)
			}
			if published := readEventRow(t, scene.database, event.ID); published.publishedAt == nil || !slices.Equal(published.destinations, row.recordedAs) {
				t.Fatalf("the retry left the event as %+v, want it published on %q", published, row.recordedAs)
			}
		})
	}
}

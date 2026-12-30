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

func TestPrivateIssueOwnerSubjectsNeverUseThePublicFamily(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		visibility string
		want       []string
	}{
		{model.ProjectPublic, []string{"notifications.dispatch.issue.BB-1.issue.updated", "notifications.dispatch.issue.BB.BB-1.issue.updated"}},
		{model.ProjectPrivate, []string{"private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated"}},
		{"", nil},
		{"unknown", nil},
	} {
		event := model.Event{ID: 71, IssueKey: new("BB-1"), Project: "BB", Type: "issue.updated", Payload: map[string]any{"secret": "private issue body"}}
		item, subjects, err := Envelope(event, "", row.visibility)
		if row.want == nil {
			if err == nil {
				t.Errorf("visibility %q published %+v on %v", row.visibility, item, subjects)
			}
			continue
		}
		if err != nil || !slices.Equal(subjects, row.want) || item.Topic != row.want[0] || item.EventID != "dispatch-71" {
			t.Errorf("visibility %q: %+v, %v, %v; want subjects %v", row.visibility, item, subjects, err, row.want)
		}
	}
}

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
	written := appendEvents(t, database, broker,
		model.Event{IssueKey: new("AA-1"), Type: "issue.updated", Actor: model.Actor{Kind: "system", ID: "issue-test"}, Payload: map[string]any{"changed": []string{"title"}, "title": "public title"}},
		model.Event{IssueKey: new("BB-1"), Type: "issue.updated", Actor: model.Actor{Kind: "system", ID: "issue-test"}, Payload: map[string]any{"changed": []string{"title"}, "title": "private BB issue body"}},
	)
	holding(t, Deps{Store: database, Publisher: hub.publisher(t), Broker: broker}).scan(ctx, unfenced{})
	if row := readEventRow(t, database, written[1].ID); row.publishedAt != nil || row.attempts != 1 {
		t.Fatalf("denied private issue was not left owed: %+v", row)
	}
	if row := readEventRow(t, database, written[0].ID); row.publishedAt == nil {
		t.Fatalf("a private issue denial held the public control: %+v", row)
	}
	for _, message := range streamMessages(t, hub.admin) {
		if sourceEventID(t, recordEnvelope(t, message.Data)) == written[1].ID {
			t.Fatalf("denied private issue reached %s", message.Subject)
		}
	}
	hub.regrant(t, full)
	if _, err := database.Pool.Exec(ctx, `update events set next_attempt_at = now() - interval '1 second' where id = $1`, written[1].ID); err != nil {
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
		t.Fatalf("public reader received %d issue frames, want both forms of AA alone", len(publicMessages))
	}
	for _, message := range publicMessages {
		item := recordEnvelope(t, message.Data)
		if sourceEventID(t, item) != written[0].ID || strings.Contains(string(message.Data), "BB") || strings.HasPrefix(message.Subject, "private.") {
			t.Fatalf("public reader received private issue evidence on %s: %s", message.Subject, message.Data)
		}
	}
	privateMessages := readPrivateRecordBarrier(t, private, privateBarrier)
	counts := map[string]int{}
	for _, message := range privateMessages {
		item := recordEnvelope(t, message.Data)
		if sourceEventID(t, item) != written[1].ID || !strings.Contains(item.Payload, "private BB issue body") {
			t.Fatalf("private issue lost its identity or payload: %+v", item)
		}
		counts[message.Subject]++
	}
	const want = "private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated"
	if len(counts) != 1 || counts[want] != 1 {
		t.Fatalf("private reader received %v, want %s once and nothing else", counts, want)
	}
	if row := readEventRow(t, database, written[1].ID); row.publishedAt == nil || !slices.Equal(row.destinations, []string{want}) {
		t.Fatalf("private issue %d did not retain its private completion: %+v", written[1].ID, row)
	}
}

func TestPrivateIssueFastBatchAndSingleRetryKeepOneStoredIdentity(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	written := appendEvents(t, scene.database, scene.broker,
		model.Event{IssueKey: new("BB-1"), Type: "issue.updated", Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: map[string]any{"changed": []string{"title"}, "title": "first"}},
		model.Event{IssueKey: new("BB-1"), Type: "issue.updated", Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: map[string]any{"changed": []string{"title"}, "title": "second"}},
		model.Event{IssueKey: new("BB-1"), Type: "issue.updated", Actor: model.Actor{Kind: "system", ID: "writer"}, Payload: map[string]any{"changed": []string{"title"}, "title": "third"}},
	)
	scene.scan(t).await(t)
	calls, beforeSingles := scene.publisher.snapshot()
	if len(calls) != 1 || len(calls[0].items) != 3 || calls[0].outcome.Stored != 3 {
		t.Fatalf("private issue events did not use one three-message batch: %+v", calls)
	}
	before := streamMessages(t, scene.conn)
	if len(before) != 3 {
		t.Fatalf("first batch stored %d messages, want one for each event", len(before))
	}
	if _, err := scene.database.Pool.Exec(t.Context(), `update events set published_at = null,
		next_attempt_at = null, published_destinations = '{}' where id = any($1::bigint[])`, []int64{written[0].ID, written[1].ID, written[2].ID}); err != nil {
		t.Fatal(err)
	}
	scene.outbox.deps.prior.startTurn(written[2].ID)
	scene.scan(t).await(t)
	afterCalls, afterSingles := scene.publisher.snapshot()
	if len(afterCalls) != len(calls) || len(afterSingles)-len(beforeSingles) != 3 {
		t.Fatalf("lost completion retry was not three single sends: batches=%d singles=%d", len(afterCalls)-len(calls), len(afterSingles)-len(beforeSingles))
	}
	after := streamMessages(t, scene.conn)
	if len(after) != 3 {
		t.Fatalf("single retry after batch stored %d messages, want the first batch's three", len(after))
	}
	for _, message := range after {
		item := recordEnvelope(t, message.Data)
		public := strings.TrimPrefix(message.Subject, "private.BB.")
		wantID := item.EventID + ":" + public
		if message.Header.Get(natsgo.MsgIdHdr) != wantID || bus.StoredMsgID(item) != wantID {
			t.Fatalf("private batch/single identity = %q / %q, want %q", message.Header.Get(natsgo.MsgIdHdr), bus.StoredMsgID(item), wantID)
		}
	}
}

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
		want             []string
	}{
		{"the copy with no project is recorded and the project turns private", []string{legacy}, []string{legacy}, model.ProjectPrivate, []string{legacy, private}},
		{"both public copies lost their completion and the project turns private", []string{legacy, canonical}, []string{}, model.ProjectPrivate, []string{legacy, canonical}},
		{"the private copy is recorded and the project turns public", []string{private}, []string{private}, model.ProjectPublic, []string{private}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newPrivateRecordScene(t)
			event := appendEvent(t, scene.database, scene.broker, model.Event{
				IssueKey: new("TT-1"), Type: "issue.updated", Actor: model.Actor{Kind: "system", ID: "writer"},
				Payload: map[string]any{"changed": []string{"title"}, "title": "retried"},
			})
			event.Project = "TT"
			item, _, err := Envelope(event, "", model.ProjectPublic)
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
			if published := readEventRow(t, scene.database, event.ID); published.publishedAt == nil {
				t.Fatalf("the retry left the event owed: %+v", published)
			}
		})
	}
}

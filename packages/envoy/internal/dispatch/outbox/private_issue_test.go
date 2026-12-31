package outbox

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func titleEvent(issue, title string) model.Event {
	return model.Event{IssueKey: &issue, Type: "issue.updated", Actor: model.Actor{Kind: "system", ID: "writer"},
		Payload: model.IssueEventPayload{Issue: model.Issue{Title: title}, Changed: []string{"title"}}}
}

// TestPrivateIssueEventsReachOnlyTheirAuthorizedReaderAfterPublishDenial refuses the publisher the
// private channel of one project's issue events, and grants it before the next try.
func TestPrivateIssueEventsReachOnlyTheirAuthorizedReaderAfterPublishDenial(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	full := recordGrant()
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
	if item.TraceID != item.EventID {
		t.Fatalf("the private issue event carries trace id %q, want its event id %q: the listener and the client refuse any other", item.TraceID, item.EventID)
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

const refusedWake = "private.BB.notifications.dispatch.issue.BB.BB-1." + report.TaskDependencyChangedEvent

type refusedLaneScene struct {
	hub              *privateRecordHub
	database, frozen *store.Store
	broker           *events.Broker
}

func newRefusedLaneScene(t *testing.T, refused string) *refusedLaneScene {
	t.Helper()
	grant := recordGrant()
	grant.PublishDeny = append(slices.Clone(grant.PublishDeny), refused)
	database := storetest.Open(t)
	seedRecordProjects(t, database)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank) values
		('AA-2', 'AA', 2, 'Another public issue', '{"kind":"user","id":"alice"}', 'V'),
		('BB-2', 'BB', 2, 'Another private issue', '{"kind":"user","id":"alice"}', 'V');
		insert into issue_links (issue_key, kind, target_key) values ('BB-1', 'blocked_by', 'AA-1')
	`); err != nil {
		t.Fatalf("make BB-1 depend on AA-1: %v", err)
	}
	frozen, _ := frozenDatabaseClock(t, database)
	return &refusedLaneScene{hub: newPrivateRecordHub(t, grant), database: database, frozen: frozen, broker: events.NewBroker()}
}

func (s *refusedLaneScene) append(t *testing.T, written ...model.Event) []model.Event {
	t.Helper()
	return appendEvents(t, s.database, s.broker, written...)
}

func (s *refusedLaneScene) scan(t *testing.T) []string {
	t.Helper()
	publisher := &laneRecordingPublisher{Publisher: s.hub.publisher(t)}
	end := holding(t, Deps{Store: s.frozen, Publisher: publisher, Broker: s.broker}).scan(testwait.Context(t), unfenced{})
	if end.failed || end.fenced {
		t.Fatalf("the pass ended %+v", end)
	}
	calls, singles := publisher.snapshot()
	sent := topicsOf(singles)
	for _, call := range calls {
		sent = append(sent, topicsOf(call.items[:call.outcome.Sent])...)
	}
	return sent
}

func (s *refusedLaneScene) takeTheSubject(t *testing.T) {
	t.Helper()
	s.hub.regrant(t, recordGrant())
	if _, err := s.database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() - interval '1 second' where published_at is null`); err != nil {
		t.Fatalf("make the owed events due: %v", err)
	}
}

func (s *refusedLaneScene) requireStored(t *testing.T, when string, want []string) {
	t.Helper()
	if got := storedInOrder(t, s.hub.admin); !slices.Equal(got, want) {
		t.Fatalf("%s the stream holds %q, want %q", when, got, want)
	}
}

func (s *refusedLaneScene) requireOwed(t *testing.T, event model.Event, attempts int, sent ...string) {
	t.Helper()
	if row := readEventRow(t, s.database, event.ID); row.publishedAt != nil || row.nextAttempt == nil || row.attempts != attempts || !slices.Equal(row.destinations, sent) {
		t.Fatalf("event %d is left as %+v, want it owed after %d attempts with %q sent", event.ID, row, attempts, sent)
	}
}

func (s *refusedLaneScene) requirePublished(t *testing.T, event model.Event, sent ...string) {
	t.Helper()
	if row := readEventRow(t, s.database, event.ID); row.publishedAt == nil || !slices.Equal(row.destinations, sent) {
		t.Fatalf("event %d is left as %+v, want it published on %q", event.ID, row, sent)
	}
}

func storedInOrder(t *testing.T, conn *natsgo.Conn) []string {
	t.Helper()
	var stored []string
	for _, message := range streamMessages(t, conn) {
		stored = append(stored, fmt.Sprintf("%d %s", envelopeEventID(t, message.Data), message.Subject))
	}
	return stored
}

func copiesOn(event model.Event, subjects ...string) []string {
	copies := make([]string, len(subjects))
	for i, subject := range subjects {
		copies[i] = fmt.Sprintf("%d %s", event.ID, subject)
	}
	return copies
}

func publicSubjectsOf(project string, event model.Event) []string {
	rest := *event.IssueKey + "." + event.Type
	return []string{"notifications.dispatch.issue." + rest, "notifications.dispatch.issue." + project + "." + rest}
}

func taskChangeEvent(issue string) model.Event {
	return model.Event{IssueKey: &issue, Type: report.TaskChangedEvent, Actor: model.Actor{Kind: "session", ID: "dependency-source"},
		Payload: report.TaskChanged{Task: "source-task"}}
}

func laterMessage(issue, id string) model.Event {
	return model.Event{IssueKey: &issue, Type: "message.created", Actor: model.Actor{Kind: "session", ID: "lane-writer"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: id, IssueKey: &issue, Body: id}}}
}

// TestAPublicEventWhoseWakeOfAPrivateIssueIsRefusedHoldsBackThatWakeAlone refuses the publisher every
// subject of the private project whose issue a public issue's event wakes, writes two more events of
// the public issue, and then grants the subjects.
func TestAPublicEventWhoseWakeOfAPrivateIssueIsRefusedHoldsBackThatWakeAlone(t *testing.T) {
	t.Parallel()
	scene := newRefusedLaneScene(t, "private.BB.>")
	first := scene.append(t, taskChangeEvent("AA-1"))[0]
	onFirst := publicSubjectsOf("AA", first)
	scene.scan(t)
	want := copiesOn(first, onFirst...)
	scene.requireStored(t, "with the first wake refused", want)
	scene.requireOwed(t, first, 1, onFirst...)

	later := scene.append(t, titleEvent("AA-1", "after a refused wake"), taskChangeEvent("AA-1"))
	title, second := later[0], later[1]
	onTitle, onSecond := publicSubjectsOf("AA", title), publicSubjectsOf("AA", second)
	scene.scan(t)
	want = slices.Concat(want, copiesOn(title, onTitle...), copiesOn(second, onSecond...))
	scene.requireStored(t, "with two more events behind the refused wake", want)
	scene.requirePublished(t, title, onTitle...)
	scene.requireOwed(t, first, 1, onFirst...)
	scene.requireOwed(t, second, 0, onSecond...)

	scene.takeTheSubject(t)
	if sent := scene.scan(t); !slices.Equal(sent, []string{refusedWake, refusedWake}) {
		t.Fatalf("once the server takes the wakes the pass sent %q, want the two wakes alone", sent)
	}
	want = slices.Concat(want, copiesOn(first, refusedWake), copiesOn(second, refusedWake))
	scene.requireStored(t, "once the server takes the wakes", want)
	scene.requirePublished(t, first, append(onFirst, refusedWake)...)
	scene.requirePublished(t, second, append(onSecond, refusedWake)...)
}

// TestAHundredEventsThatOweARefusedWakeHoldBackTheNextEventOfTheirIssueAlone fills one issue's batch
// with events that each owe a refused wake, and writes one more event of that issue and one of
// another issue.
func TestAHundredEventsThatOweARefusedWakeHoldBackTheNextEventOfTheirIssueAlone(t *testing.T) {
	t.Parallel()
	scene := newRefusedLaneScene(t, "private.BB.>")
	waking := make([]model.Event, 100)
	for i := range waking {
		waking[i] = taskChangeEvent("AA-1")
	}
	waking = scene.append(t, waking...)
	scene.scan(t)
	var want, wakes []string
	for _, event := range waking {
		want = append(want, copiesOn(event, publicSubjectsOf("AA", event)...)...)
		wakes = append(wakes, copiesOn(event, refusedWake)...)
	}
	scene.requireStored(t, "with every wake owed", want)
	if owed := unpublishedCount(t, scene.database); owed != len(waking) {
		t.Fatalf("%d events are owed, want each of the %d whose wake is refused", owed, len(waking))
	}

	later := scene.append(t, titleEvent("AA-1", "behind a hundred"), titleEvent("AA-2", "of another issue"))
	behind, other := later[0], later[1]
	scene.scan(t)
	want = append(want, copiesOn(other, publicSubjectsOf("AA", other)...)...)
	scene.requireStored(t, "with one more event of each issue", want)
	if row := readEventRow(t, scene.database, behind.ID); row.publishedAt != nil || row.attempts != 0 || len(row.destinations) != 0 {
		t.Fatalf("the event behind a hundred owed ones is left as %+v, want it untried", row)
	}

	scene.takeTheSubject(t)
	scene.scan(t)
	want = slices.Concat(want, wakes, copiesOn(behind, publicSubjectsOf("AA", behind)...))
	scene.requireStored(t, "once the server takes the wakes", want)
	if owed := unpublishedCount(t, scene.database); owed != 0 {
		t.Fatalf("%d events are still owed once the server takes the wakes, want none", owed)
	}
}

// TestALaterEventOfAPrivateIssueIsNotSentBeforeARefusedOne refuses the publisher one subject of a
// private issue, and writes events of the issue on a subject that the server takes, one in the
// refused event's batch and one after it.
func TestALaterEventOfAPrivateIssueIsNotSentBeforeARefusedOne(t *testing.T) {
	t.Parallel()
	const (
		refused = "private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated"
		taken   = "private.BB.notifications.dispatch.issue.BB.BB-1.message.created"
		control = "private.BB.notifications.dispatch.issue.BB.BB-2.message.created"
	)
	scene := newRefusedLaneScene(t, refused)
	written := scene.append(t, titleEvent("BB-1", "refused"), laterMessage("BB-1", "beside"), laterMessage("BB-2", "control"))
	first, beside, other := written[0], written[1], written[2]
	scene.scan(t)
	want := copiesOn(other, control)
	scene.requireStored(t, "with the issue's first event refused", want)

	after := scene.append(t, laterMessage("BB-1", "after"))[0]
	scene.scan(t)
	scene.requireStored(t, "with an event written after the refusal", want)
	scene.requirePublished(t, other, control)
	scene.requireOwed(t, first, 1)
	scene.requireOwed(t, beside, 0)
	scene.requireOwed(t, after, 0)

	scene.takeTheSubject(t)
	scene.scan(t)
	want = slices.Concat(want, copiesOn(first, refused), copiesOn(beside, taken), copiesOn(after, taken))
	scene.requireStored(t, "once the server takes the subject", want)
	scene.requirePublished(t, first, refused)
	scene.requirePublished(t, beside, taken)
	scene.requirePublished(t, after, taken)
}

// TestAPrivateEventThatNoStreamTakesStaysOwedAndIsOnNoPublicSubject takes the private subjects off
// the stream, and writes an event of a private issue and one of a public issue.
func TestAPrivateEventThatNoStreamTakesStaysOwedAndIsOnNoPublicSubject(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	js, err := scene.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	bustest.SetStreamSubjects(t, js, slices.DeleteFunc(bus.StreamCarriedSubjects(), func(subject string) bool {
		return strings.HasPrefix(subject, contracts.PrivatePrefix)
	}))
	written := appendEvents(t, scene.database, scene.broker, titleEvent("BB-1", "private title"), titleEvent("AA-1", "public title"))
	hidden, open := written[0], written[1]
	scene.scan(t).await(t)
	if got, want := storedInOrder(t, scene.conn), copiesOn(open, publicSubjectsOf("AA", open)...); !slices.Equal(got, want) {
		t.Fatalf("the stream holds %q, want the public event's copies %q alone", got, want)
	}
	if row := readEventRow(t, scene.database, hidden.ID); row.publishedAt != nil || row.attempts == 0 || row.nextAttempt == nil || len(row.destinations) != 0 {
		t.Fatalf("the private event that no stream takes is left as %+v, want it owed after an attempt", row)
	}
	scene.assertPublishedWithoutAttempts(t, []model.Event{open})
}

// TestOneOwnersRunKeepsItsOrderAcrossPublicAndPrivateSubjects writes events of one issue before its
// project turns private, while it is private and once it is public again, and sends them in one pass.
func TestOneOwnersRunKeepsItsOrderAcrossPublicAndPrivateSubjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		window  int
		batches []int
	}{
		{"one fast batch", 200, []int{10}},
		{"one send at a time", 1, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newSendLaneScene(t)
			scene.outbox.deps.LaneWindow = row.window
			before := appendEvents(t, scene.database, scene.broker, titleEvent("TT-1", "before 1"), titleEvent("TT-1", "before 2"))
			scene.switchTo(t, model.ProjectPrivate)
			hidden := appendEvents(t, scene.database, scene.broker, titleEvent("TT-1", "private 1"), titleEvent("TT-1", "private 2"))
			scene.switchTo(t, model.ProjectPublic)
			after := appendEvents(t, scene.database, scene.broker, titleEvent("TT-1", "after 1"), titleEvent("TT-1", "after 2"))
			scene.scan(t).await(t)

			var want []string
			for _, event := range before {
				want = append(want, copiesOn(event, publicSubjectsOf("TT", event)...)...)
			}
			for _, event := range hidden {
				want = append(want, copiesOn(event, "private.TT.notifications.dispatch.issue.TT.TT-1.issue.updated")...)
			}
			for _, event := range after {
				want = append(want, copiesOn(event, publicSubjectsOf("TT", event)...)...)
			}
			got := slices.DeleteFunc(storedInOrder(t, scene.conn), func(stored string) bool {
				return !strings.HasSuffix(stored, ".issue.updated")
			})
			if !slices.Equal(got, want) {
				t.Fatalf("the stream holds the issue's copies in the order %q, want %q", got, want)
			}
			calls, _ := scene.publisher.snapshot()
			var batches []int
			for _, call := range calls {
				batches = append(batches, call.outcome.Stored)
			}
			if !slices.Equal(batches, row.batches) {
				t.Fatalf("the pass stored fast batches of %v messages, want %v", batches, row.batches)
			}
			scene.assertPublishedWithoutAttempts(t, slices.Concat(before, hidden, after))
		})
	}
}

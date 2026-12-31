package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTaskDependencyWakesUsePrivateTargetsAndOneCanonicalIdentity(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		source, target, subject string
		stateOnly               bool
	}{
		{source: "public", target: "public", subject: "notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"},
		{source: "public", target: "private", subject: "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"},
		{source: "private", target: "public", subject: "notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"},
		{source: "private", target: "private", subject: "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"},
		{source: "private", target: "public", subject: "notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed", stateOnly: true},
		{source: "private", target: "private", subject: "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed", stateOnly: true},
	} {
		t.Run(fmt.Sprintf("%s to %s, state only %t", row.source, row.target, row.stateOnly), func(t *testing.T) {
			t.Parallel()
			for _, history := range []string{"new", "lost completion", "recorded public receipt"} {
				t.Run(history, func(t *testing.T) {
					t.Parallel()
					scene := newPrivateRecordScene(t)
					seedRecordProjects(t, scene.database)
					if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = case key when 'AA' then $1 else $2 end where key in ('AA', 'BB')`, row.source, row.target); err != nil {
						t.Fatal(err)
					}
					written := appendEvents(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
						Actor: model.Actor{Kind: "session", ID: "dependency-source"}, Payload: report.TaskChanged{Task: "work"}})[0]
					deliveryTable := "events"
					if row.stateOnly {
						activateStateOnly(t, scene.database)
						deliveryTable = "event_delivery_state"
					}
					scene.outbox.deps.TaskPlanDependents = eachSource(func(_ context.Context, _ store.Queryer, source string) ([]string, error) {
						if source != "AA-1" {
							return nil, fmt.Errorf("unexpected source %s", source)
						}
						return []string{"BB-1"}, nil
					})
					const public = "notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"
					source, err := envelope(written, "", nil)
					if err != nil {
						t.Fatal(err)
					}
					old, err := taskDependentDestination(source, written.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
					if err != nil {
						t.Fatal(err)
					}
					if history != "new" {
						if err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
							_, err := retainLegacyTaskWake(t.Context(), tx, written.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
							return err
						}); err != nil {
							t.Fatal(err)
						}
						if err := scene.client.PublishStoredAs(t.Context(), public, *old.envelope, bus.StoredMsgID(*old.envelope)); err != nil {
							t.Fatal(err)
						}
					}
					if history == "recorded public receipt" {
						if _, err := scene.database.Pool.Exec(t.Context(), `update `+deliveryTable+` set published_destinations = array[$2::text] where id = $1`, written.ID, public); err != nil {
							t.Fatal(err)
						}
					}
					scene.scan(t).await(t)
					receiptID := written.ID
					if row.stateOnly && history != "recorded public receipt" {
						if err := scene.database.Pool.QueryRow(t.Context(), `select target_event_id from outbox_task_reconciliations where source_event_id = $1 and target_issue = 'BB-1'`, written.ID).Scan(&receiptID); err != nil || receiptID == written.ID {
							t.Fatalf("hidden source did not create target-owned work: %d %v", receiptID, err)
						}
					} else if targets := countBB1Events(t, scene.database); targets != 0 {
						t.Fatalf("the wake got %d events of the woken issue, want it sent under its source's event alone", targets)
					}
					type storedWake struct {
						subject, messageID string
						receipt            int64
					}
					var got, want []storedWake
					if history != "new" {
						want = append(want, storedWake{public, bus.StoredMsgID(*old.envelope), written.ID})
					}
					if history == "new" || receiptID != written.ID {
						own := *old.envelope
						own.EventID = events.EnvelopeEventID(receiptID)
						own.DedupeKey = own.EventID + ":dependency:BB-1"
						want = append(want, storedWake{row.subject, bus.StoredMsgID(own), receiptID})
					}
					for _, message := range streamMessages(t, scene.conn) {
						if !strings.HasSuffix(message.Subject, "."+report.TaskDependencyChangedEvent) {
							continue
						}
						item := recordEnvelope(t, message.Data)
						privateRecordDependencyWake(t, message.Subject, item)
						got = append(got, storedWake{message.Subject, message.Header.Get(natsgo.MsgIdHdr), sourceEventID(t, item)})
					}
					if !slices.Equal(got, want) {
						t.Fatalf("stored wakes %+v, want %+v", got, want)
					}
					if source := readTaskWakeDelivery(t, scene.database, written.ID); source.publishedAt == nil {
						t.Fatalf("source was not published: %+v", source)
					}
					receipt := readTaskWakeDelivery(t, scene.database, receiptID)
					if receipt.publishedAt == nil || !slices.ContainsFunc(receipt.destinations, func(subject string) bool { return subjectnames.OldForm(subject) == public }) {
						t.Fatalf("wake was not completed under its stored receipt: %+v", receipt)
					}
				})
			}
		})
	}
}

func requireOwedKeys(t *testing.T, database *store.Store, id int64, want []string, wantSeq int) {
	t.Helper()
	var owed []string
	var seq int
	if err := database.Pool.QueryRow(t.Context(), `select owed_keys, owed_seq from event_delivery where id = $1`, id).Scan(&owed, &seq); err != nil || !slices.Equal(owed, want) || seq != wantSeq {
		t.Fatalf("event %d owes %v as of sequence %d, want %v as of %d: %v", id, owed, seq, want, wantSeq, err)
	}
}

func TestAWakeWithALostAnswerReachesItsIssueOnceAfterItsSourceTurnsPrivate(t *testing.T) {
	t.Parallel()
	for _, stateOnly := range []bool{false, true} {
		for _, stored := range []bool{false, true} {
			t.Run(fmt.Sprintf("state only %t, stored %t", stateOnly, stored), func(t *testing.T) {
				t.Parallel()
				acknowledgements := clocktest.New(time.Now())
				scene := newLaneSceneForIssue(t, "TT-1", bus.WithPublishAcknowledgementClock(acknowledgements))
				seedRecordProjects(t, scene.database)
				if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'BB'`); err != nil {
					t.Fatal(err)
				}
				source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
					Actor: model.Actor{Kind: "session", ID: "dependency-source"}, Payload: report.TaskChanged{Task: "work"}})
				scene.outbox.deps.TaskPlanDependents = eachSource(func(context.Context, store.Queryer, string) ([]string, error) { return []string{"BB-1"}, nil })
				schedule := newFaultSchedule(t, scene, []model.Event{source}, stateOnly)

				send := scene.proxy.Withhold(inlineBB1Wake, "")
				defer send.Drop()
				run := scene.scan(t)
				testwait.Receive(t, "the inline wake withheld", send.Held())
				waitFor(t, "the answers to the source's own two subjects read", func() bool {
					answered, _, _ := sendSeries(t, scene.registry, sendOwnerTopic, "1")
					return answered == 2
				})
				before := 2
				var answer *testnats.Withheld
				if stored {
					before++
					answer = scene.proxy.WithholdPublishAck(bus.Stream, uint64(before))
					defer answer.Drop()
					send.Release()
					testwait.Receive(t, "the inline wake stored with its answer withheld", answer.Held())
				}
				expireAcknowledgement(t, acknowledgements, "the inline wake's acknowledgement wait")
				run.await(t)
				send.Drop()
				if answer != nil {
					answer.Drop()
				}
				if row := schedule.read(t, source.ID); row.publishedAt != nil || row.attempts != 1 || slices.Contains(row.destinations, inlineBB1Wake) {
					t.Fatalf("setup: the source with the unanswered wake is %+v, want it owed after one attempt", row)
				}
				if mapped, inline := readBB1Pair(t, scene.database, source.ID); mapped != 0 || inline != inlineBB1Wake {
					t.Fatalf("setup: the pair names event %d and inline wake %q, want the inline wake", mapped, inline)
				}
				requireOwedKeys(t, scene.database, source.ID, []string{inlineBB1Wake}, 1)
				if count := len(streamMessages(t, scene.conn)); count != before {
					t.Fatalf("setup: the stream holds %d messages, want %d", count, before)
				}

				if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'AA'`); err != nil {
					t.Fatal(err)
				}
				later := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: "issue.updated",
					Actor: model.Actor{Kind: "session", ID: "dependency-source"}, Payload: model.IssueEventPayload{Changed: []string{"title"}}})
				schedule.makeDue(t)
				scene.scan(t).await(t)

				schedule.waitForMarks(t)
				requireOwedKeys(t, scene.database, source.ID, nil, 2)
				targetID, inline := readBB1Pair(t, scene.database, source.ID)
				var wantWakes []int64
				if stateOnly {
					if targetID == 0 || inline != "" || countBB1Events(t, scene.database) != 1 {
						t.Fatalf("the pair names event %d and inline wake %q, want the target issue's one event", targetID, inline)
					}
					if row := readTaskWakeDelivery(t, scene.database, targetID); row.publishedAt == nil || !slices.Equal(row.destinations, []string{inlineBB1Wake}) {
						t.Fatalf("the target's own event is %+v, want it published on its issue's subject", row)
					}
					wantWakes = []int64{targetID}
				} else {
					if targetID != 0 || inline != inlineBB1Wake || countBB1Events(t, scene.database) != 0 {
						t.Fatalf("the pair names event %d and inline wake %q, want the inline wake alone", targetID, inline)
					}
					if row := readTaskWakeDelivery(t, scene.database, source.ID); !slices.Contains(row.destinations, inlineBB1Wake) {
						t.Fatalf("the source is %+v, want its wake recorded on it", row)
					}
					if !stored {
						wantWakes = []int64{source.ID}
					}
				}
				if row := readTaskWakeDelivery(t, scene.database, later.ID); row.publishedAt == nil {
					t.Fatalf("the source owner's later event did not follow: %+v", row)
				}
				var hidden, wakes []int64
				for _, message := range streamMessages(t, scene.conn)[before:] {
					item := recordEnvelope(t, message.Data)
					switch {
					case message.Subject == inlineBB1Wake && !strings.Contains(string(message.Data), "AA"):
						privateRecordDependencyWake(t, message.Subject, item)
						wakes = append(wakes, sourceEventID(t, item))
					case strings.HasPrefix(message.Subject, "private.AA."):
						hidden = append(hidden, sourceEventID(t, item))
					default:
						t.Fatalf("the hidden project reached %s: %s", message.Subject, message.Data)
					}
				}
				if want := []int64{later.ID}; !slices.Equal(wakes, wantWakes) || !slices.Equal(hidden, want) {
					t.Fatalf("after the change the target's subject holds events %v, want %v, and the private lane %v, want %v", wakes, wantWakes, hidden, want)
				}
			})
		}
	}
}

func TestARefusedWakeGoesAsATargetEventOnceItsUnpublishedSourceTurnsPrivate(t *testing.T) {
	t.Parallel()
	database, broker := storetest.Open(t), events.NewBroker()
	seedRecordProjects(t, database)
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'BB'`); err != nil {
		t.Fatal(err)
	}
	source := appendEvent(t, database, broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	topic := contracts.DispatchIssueSubject("AA", "AA-1", report.TaskChangedEvent)
	publisher := &refusingPublisher{refuse: inlineBB1Wake, fail: topic, failure: errors.New("the server answered with an error"), attempts: map[string]int{}}
	shifted, _ := frozenDatabaseClock(t, database)
	deps := Deps{Store: shifted, Publisher: publisher, Broker: broker,
		TaskPlanDependents: eachSource(func(context.Context, store.Queryer, string) ([]string, error) { return []string{"BB-1"}, nil })}

	holding(t, deps).scan(t.Context(), unfenced{})
	row := readRefusedRow(t, database, source.ID)
	if _, refused := row.refused[inlineBB1Wake]; !refused || row.publishedAt != nil || row.attempts != 1 {
		t.Fatalf("setup: the source is %+v, want its wake refused for good and its topic owed", row)
	}

	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'AA'`); err != nil {
		t.Fatal(err)
	}
	activateStateOnly(t, database)
	owedAgain := func() {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state set next_attempt_at = now() where id = $1`, source.ID); err != nil {
			t.Fatal(err)
		}
	}
	publisher.refuse, publisher.fail = "", contracts.PrivateSubject("AA", topic)
	owedAgain()
	holding(t, deps).scan(t.Context(), unfenced{})
	if row := readFaultSchedule(t, database, "event_delivery_state", source.ID); row.publishedAt != nil || row.attempts != 2 || row.failure == nil || !strings.Contains(*row.failure, publisher.failure.Error()) {
		t.Fatalf("setup: the source is %+v with failure %s, want its private topic owed because the server failed it a second time", row, publishFailure(row.failure))
	}
	requireOwedKeys(t, database, source.ID, []string{model.OwedTopicFamily}, 1)
	targetID, inline := readBB1Pair(t, database, source.ID)
	if targetID == 0 || inline != "" {
		t.Fatalf("a refusal stood for a receipt: the pair names event %d and inline wake %q", targetID, inline)
	}

	publisher.allow()
	owedAgain()
	holding(t, deps).scan(t.Context(), unfenced{})
	if row := readFaultSchedule(t, database, "event_delivery_state", source.ID); row.publishedAt == nil {
		t.Fatalf("the source is %+v with failure %s, want it published", row, publishFailure(row.failure))
	}
	requireOwedKeys(t, database, source.ID, nil, 1)
	var wakes []string
	for _, item := range publisher.items {
		if item.Topic == inlineBB1Wake {
			wakes = append(wakes, item.EventID)
		}
	}
	if want := []string{events.EnvelopeEventID(targetID)}; !slices.Equal(wakes, want) || countBB1Events(t, database) != 1 {
		t.Fatalf("the target's subject took events %v of its issue's %d, want %v alone", wakes, countBB1Events(t, database), want)
	}
}

func TestAWakeOfASourceWrittenWhilePrivateNamesNothingOfItOnceItsProjectIsPublic(t *testing.T) {
	t.Parallel()
	database, broker := storetest.Open(t), events.NewBroker()
	seedRecordProjects(t, database)
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'BB'`); err != nil {
		t.Fatal(err)
	}
	if err := switchVisibility(t.Context(), database, broker, "AA", model.ProjectPrivate); err != nil {
		t.Fatal(err)
	}
	source := appendEvent(t, database, broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	publisher := &refusingPublisher{fail: inlineBB1Wake, failure: errors.New("the server answered with an error"), attempts: map[string]int{}}
	holding(t, Deps{Store: database, Publisher: publisher, Broker: broker,
		TaskPlanDependents: eachSource(func(context.Context, store.Queryer, string) ([]string, error) { return []string{"BB-1"}, nil }),
	}).scan(t.Context(), unfenced{})
	if row := readTaskWakeDelivery(t, database, source.ID); row.publishedAt != nil || row.attempts != 1 {
		t.Fatalf("setup: the source is %+v, want its wake owed after one attempt", row)
	}
	if mapped, inline := readBB1Pair(t, database, source.ID); mapped != 0 || inline != inlineBB1Wake {
		t.Fatalf("setup: the pair names event %d and inline wake %q, want the inline wake", mapped, inline)
	}

	if err := switchVisibility(t.Context(), database, broker, "AA", model.ProjectPublic); err != nil {
		t.Fatal(err)
	}
	activateStateOnly(t, database)
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state set next_attempt_at = now() where id = $1`, source.ID); err != nil {
		t.Fatal(err)
	}
	restarted := &refusingPublisher{attempts: map[string]int{}}
	deps := Deps{Store: database, Publisher: restarted, Broker: events.NewBroker(),
		TaskPlanDependents: eachSource(func(context.Context, store.Queryer, string) ([]string, error) { return nil, nil })}
	for range 2 {
		holding(t, deps).scan(t.Context(), unfenced{})
	}
	if row := readTaskWakeDelivery(t, database, source.ID); row.publishedAt == nil {
		t.Fatalf("the source is %+v, want it published", row)
	}
	targetID, inline := readBB1Pair(t, database, source.ID)
	if targetID == 0 || inline != "" || countBB1Events(t, database) != 1 {
		t.Fatalf("the pair names event %d and inline wake %q, want the woken issue's one event", targetID, inline)
	}
	var written time.Time
	if err := database.Pool.QueryRow(t.Context(), `select created_at from events where id = $1`, targetID).Scan(&written); err != nil {
		t.Fatal(err)
	}
	var wakes []contracts.Envelope
	for _, item := range restarted.items {
		if item.Topic == inlineBB1Wake {
			wakes = append(wakes, item)
		}
	}
	if len(wakes) != 1 || wakes[0].EventID != events.EnvelopeEventID(targetID) || wakes[0].IssuedAt != written.UnixMilli() {
		t.Fatalf("the woken issue took %+v, want one wake with the number and the time of its own event %d", wakes, targetID)
	}
	privateRecordDependencyWake(t, wakes[0].Topic, wakes[0])
}

func TestPrivateDependencyPublishDenialLeavesNoPublicWake(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	full := recordGrant()
	denied := full
	denied.PublishDeny = append(slices.Clone(full.PublishDeny), "private.BB.notifications.dispatch.issue.>")
	hub := newPrivateRecordHub(t, denied)
	database, broker := storetest.Open(t), events.NewBroker()
	seedRecordProjects(t, database)
	writeRecordPair(t, database, broker, "BB", "BB-1")
	client := hub.publisher(t)
	holding(t, Deps{Store: database, Publisher: client, Broker: broker}).scan(ctx, unfenced{})
	for _, message := range streamMessages(t, hub.admin) {
		if strings.HasSuffix(message.Subject, "."+report.TaskDependencyChangedEvent) {
			t.Fatalf("denied private wake reached %s", message.Subject)
		}
	}
	for _, record := range recordRowsOf(t, database, "BB-1") {
		if record.typ == model.PlanRecordedEventType {
			if row := readEventRow(t, database, record.id); row.publishedAt != nil || row.attempts != 1 {
				t.Fatalf("denied wake was not kept owed: %+v", row)
			}
		}
	}
	hub.regrant(t, full)
	client = hub.publisher(t)
	if _, err := database.Pool.Exec(ctx, `update events set next_attempt_at = now() - interval '1 second' where published_at is null`); err != nil {
		t.Fatal(err)
	}
	holding(t, Deps{Store: database, Publisher: client, Broker: broker}).scan(ctx, unfenced{})
	count := 0
	for _, message := range streamMessages(t, hub.admin) {
		if !strings.HasSuffix(message.Subject, "."+report.TaskDependencyChangedEvent) {
			continue
		}
		if message.Subject != "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed" {
			t.Fatalf("retry leaked on %s", message.Subject)
		}
		count++
	}
	if count != 1 {
		t.Fatalf("private wake stored %d times after restoring its grant", count)
	}
}

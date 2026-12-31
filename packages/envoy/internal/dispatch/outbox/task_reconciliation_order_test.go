package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func appendBB1Target(t *testing.T, database *store.Store, broker *events.Broker) model.Event {
	t.Helper()
	source := appendEvent(t, database, broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	var target model.Event
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		var err error
		target, err = appendTaskReconciliation(t.Context(), tx, broker, source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if target.ID == 0 {
		t.Fatal("the pair got no target event")
	}
	if _, err := database.Pool.Exec(t.Context(), `update events set published_at = now() where id = $1`, source.ID); err != nil {
		t.Fatal(err)
	}
	return target
}

func issueMessage(issue, body string) model.Event {
	return model.Event{IssueKey: new(issue), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "6b1b1c5e-0d3a-4c38-9b7e-0a5f8a0c0808", IssueKey: new(issue), Body: body}}}
}

func messageSubjects(project, issue string) []string {
	return []string{contracts.LegacyDispatchIssueSubject(issue, "message.created"), contracts.DispatchIssueSubject(project, issue, "message.created")}
}

func TestATargetEventIsSentBeforeTheLaterEventsOfItsIssue(t *testing.T) {
	t.Parallel()
	for _, mode := range deliveryWriteModes() {
		for _, row := range []struct {
			name  string
			delay string
			fails bool
			held  bool
		}{
			{name: "its send fails", delay: "0", fails: true, held: true},
			{name: "it is not due", delay: "1 hour", held: true},
			{name: "both are due", delay: "0"},
		} {
			t.Run(mode+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				database, broker := storetest.Open(t), events.NewBroker()
				seedRecordProjects(t, database)
				if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'BB'`); err != nil {
					t.Fatal(err)
				}
				target := appendBB1Target(t, database, broker)
				later := appendEvent(t, database, broker, issueMessage("BB-1", "later"))
				deliveryWriteActivate(t, database, mode)
				relation := deliveryWriteRelation(mode)
				if _, err := database.Pool.Exec(t.Context(), `update `+relation+` set next_attempt_at = now() + $2::text::interval where id = $1`, target.ID, row.delay); err != nil {
					t.Fatal(err)
				}
				publisher := &refusingPublisher{attempts: map[string]int{}}
				if row.fails {
					publisher.fail, publisher.failure = inlineBB1Wake, errors.New("the server answered with an error")
				}
				deps := Deps{Store: database, Publisher: publisher, Broker: broker}

				holding(t, deps).scan(t.Context(), unfenced{})
				if row.held {
					first, second := readFaultSchedule(t, database, relation, target.ID), readFaultSchedule(t, database, relation, later.ID)
					if first.publishedAt != nil || (first.attempts == 1) != row.fails {
						t.Fatalf("setup: the target event is %+v, want it owed", first)
					}
					if _, sent := publisher.snapshot(); len(sent) != 0 || second.publishedAt != nil || second.attempts != 0 {
						t.Fatalf("the later event of the issue went to %v and is %+v, want it to wait for the target event with no attempt counted", sent, second)
					}
					requireOwedKeys(t, database, later.ID, []string{model.OwedTopicFamily}, later.Seq)
					if row.fails {
						requireOwedKeys(t, database, target.ID, []string{model.OwedTopicFamily}, later.Seq)
					}
					publisher.allow()
					deliveryWriteMakeDue(t, database, mode)
					holding(t, deps).scan(t.Context(), unfenced{})
				}

				want := append([]string{inlineBB1Wake}, messageSubjects("BB", "BB-1")...)
				if _, sent := publisher.snapshot(); !slices.Equal(sent, want) {
					t.Fatalf("the issue's events went to %v, want %v", sent, want)
				}
				for _, id := range []int64{target.ID, later.ID} {
					if got := readFaultSchedule(t, database, relation, id); got.publishedAt == nil {
						t.Fatalf("event %d is %+v with failure %s, want it published", id, got, publishFailure(got.failure))
					}
				}
			})
		}
	}
}

func TestATargetEventSharesTheTopicChainOfItsIssue(t *testing.T) {
	t.Parallel()
	const session = "notifications.agent.s1"
	target := &batchEvent{
		pendingEvent: pendingEvent{event: model.Event{ID: 1, IssueKey: new("BB-1"), Project: "BB", Type: report.TaskDependencyChangedEvent}, owner: "BB-1", due: true},
		item:         contracts.Envelope{Topic: inlineBB1Wake},
		delivered:    recordedSet{},
	}
	planned, err := eventDestinations(target, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.destinationsOf = planned.list
	later := &batchEvent{
		pendingEvent: pendingEvent{event: model.Event{ID: 2, IssueKey: new("BB-1"), Project: "BB", Type: "message.created"}, owner: "BB-1", due: true},
		delivered:    recordedSet{},
	}
	for _, subject := range append(messageSubjects("BB", "BB-1"), session) {
		later.destinationsOf = append(later.destinationsOf, destination{subject: subject})
	}

	chains := planChains([]*batchEvent{target, later})
	if len(chains) != 2 {
		t.Fatalf("one issue's topic sends and one session's copy are on %d chains, want two", len(chains))
	}
	var topics []string
	for _, send := range chains[0].sends {
		topics = append(topics, send.dest.subject)
	}
	if want := append([]string{inlineBB1Wake}, messageSubjects("BB", "BB-1")...); !slices.Equal(topics, want) {
		t.Fatalf("the issue's topic chain sends %v, want %v", topics, want)
	}
	if copied := chains[1].sends[0]; copied.dest.subject != session || copied.after != chains[0].sends[0] {
		t.Fatalf("the later event's copy on %s waits for %+v, want it to wait for the target event's send", copied.dest.subject, copied.after)
	}
}

func TestAFailedInlineWakeHoldsNoEventOfItsSourcesOwner(t *testing.T) {
	t.Parallel()
	for _, mode := range deliveryWriteModes() {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			database, broker := storetest.Open(t), events.NewBroker()
			seedRecordProjects(t, database)
			if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'BB'`); err != nil {
				t.Fatal(err)
			}
			source := appendEvent(t, database, broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
				Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
			second := appendEvent(t, database, broker, issueMessage("AA-1", "second"))
			deliveryWriteActivate(t, database, mode)
			relation := deliveryWriteRelation(mode)
			publisher := &refusingPublisher{fail: inlineBB1Wake, failure: errors.New("the server answered with an error"), attempts: map[string]int{}}
			deps := Deps{Store: database, Publisher: publisher, Broker: broker,
				TaskPlanDependents: eachSource(func(context.Context, store.Queryer, string) ([]string, error) { return []string{"BB-1"}, nil })}

			holding(t, deps).scan(t.Context(), unfenced{})
			if row := readFaultSchedule(t, database, relation, source.ID); row.publishedAt != nil || row.attempts != 1 {
				t.Fatalf("setup: the source is %+v, want its wake owed after one attempt", row)
			}
			requireOwedKeys(t, database, source.ID, []string{inlineBB1Wake}, second.Seq)
			if row := readFaultSchedule(t, database, relation, second.ID); row.publishedAt == nil {
				t.Fatalf("the next event of the source's issue is %+v, want it published past the failed wake", row)
			}

			if _, err := database.Pool.Exec(t.Context(), `update `+relation+` set next_attempt_at = now() + interval '1 hour' where id = $1`, source.ID); err != nil {
				t.Fatal(err)
			}
			third := appendEvent(t, database, broker, issueMessage("AA-1", "third"))
			holding(t, deps).scan(t.Context(), unfenced{})
			if row := readFaultSchedule(t, database, relation, third.ID); row.publishedAt == nil {
				t.Fatalf("an event of the source's issue is %+v, want it published while the wake is not due", row)
			}
			if attempts, _ := publisher.snapshot(); attempts[inlineBB1Wake] != 1 {
				t.Fatalf("the wake was sent %d times, want once", attempts[inlineBB1Wake])
			}
		})
	}
}

func TestAMentionCopyWaitsForAnUnsentTargetEventOfItsIssue(t *testing.T) {
	t.Parallel()
	for _, mode := range deliveryWriteModes() {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			database, broker := storetest.Open(t), events.NewBroker()
			seedRecordProjects(t, database)
			mention := func() model.Event {
				t.Helper()
				return appendEvent(t, database, broker, model.Event{IssueKey: new("BB-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: model.CommentEventPayload{Comment: model.Comment{IssueKey: new("BB-1"), Body: "@s1 look"}}})
			}
			earlier, first := appendEvent(t, database, broker, issueMessage("BB-1", "earlier")), mention()
			target := appendBB1Target(t, database, broker)
			deliveryWriteActivate(t, database, mode)
			set := func(id int64, state string) {
				t.Helper()
				if _, err := database.Pool.Exec(t.Context(), `update `+deliveryWriteRelation(mode)+` set `+state+` where id = $1`, id); err != nil {
					t.Fatal(err)
				}
			}
			waitsBehind := func(when string, comment model.Event, want int64) {
				t.Helper()
				by, err := copyrule.Holder(t.Context(), database.Pool, comment.ID, contracts.LegacyAgentSubject("s1"), nil)
				if err != nil {
					t.Fatal(err)
				}
				if (by == nil) != (want == 0) || (by != nil && by.EventID != want) {
					t.Fatalf("%s: the copy of event %d waits behind %s, want event %d, 0 being nothing", when, comment.ID, describeHolder(by), want)
				}
			}
			set(earlier.ID, fmt.Sprintf(`owed_keys = '{}', owed_seq = %d`, first.Seq))
			waitsBehind("an earlier event recorded before the target event was appended", first, 0)

			second := mention()
			set(earlier.ID, `published_at = now()`)
			set(first.ID, `published_at = now()`)
			waitsBehind("a target event never recorded", second, target.ID)
			set(target.ID, fmt.Sprintf(`owed_keys = array['%s'], owed_seq = %d`, model.OwedTopicFamily, second.Seq))
			waitsBehind("a target event that owes its issue's topic", second, target.ID)
			set(target.ID, `published_at = now()`)
			waitsBehind("a target event published", second, 0)
		})
	}
}

package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
)

var errTopicTakesNothing = errors.New("the topic takes nothing")

type failingBus struct {
	Publisher
	topic  error
	topics chan string
}

func (b *failingBus) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return failingBusWindow{Sender: b.Publisher.WindowUntil(deadline), bus: b}
}

type failingBusWindow struct {
	envoybustest.Sender
	bus *failingBus
}

func (w failingBusWindow) PublishAsync(item contracts.Envelope) <-chan error {
	if w.bus.topic != nil {
		return answered(w.bus.topic)
	}
	stored := w.Sender.PublishAsync(item)
	if w.bus.topics == nil {
		return stored
	}
	answer := make(chan error, 1)
	go func() {
		answer <- <-stored
		w.bus.topics <- item.SourceEventID
	}()
	return answer
}

type triedRig struct {
	*servedRig
	bus    *failingBus
	claims *brokenClaims
	ends   *[]rolesend.End
	ahead  atomic.Int64
}

func newTriedRig(t *testing.T) *triedRig {
	t.Helper()
	rig := &triedRig{bus: &failingBus{}, claims: &brokenClaims{}}
	rig.servedRig = newServedRig(t, func(deps *Deps) {
		rig.bus.Publisher, deps.Publisher = deps.Publisher, rig.bus
		rig.claims.ClaimStore, deps.RoleClaims = deps.RoleClaims, rig.claims
		rig.ends = capturedEnds(deps)
		deps.clock = func() time.Time { return time.Now().Add(time.Duration(rig.ahead.Load())) }
	})
	return rig
}

const (
	failure      = "forbidden_caller"
	failureWords = "(`" + failure + "`)"
)

func (rig *triedRig) requireCause(t *testing.T, event model.Event, cause string) {
	t.Helper()
	for _, end := range slices.Backward(*rig.ends) {
		if end.EventID == event.ID {
			if !strings.Contains(end.Known.Why, cause) {
				t.Errorf("the end of event %d gives the cause %q, want %q in it", event.ID, end.Known.Why, cause)
			}
			return
		}
	}
	t.Errorf("event %d has no end, want one that gives the cause %q", event.ID, cause)
}

func (rig *triedRig) fail() {
	rig.told.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: failure})
}

func (rig *triedRig) lose() {
	rig.told.tell(rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored})
}

func (rig *triedRig) keep() {
	rig.told.tell(rolesend.Answer{Outcome: rolesend.Stored})
}

func (rig *triedRig) restart(t *testing.T) {
	t.Helper()
	rig.outbox = holding(t, rig.outbox.deps)
}

func (rig *triedRig) expireNewest(t *testing.T, event model.Event, forwardUnconfirmed bool) {
	t.Helper()
	notice := expiryNoticeOf(t, rig.route, newestCopyOf(t, rig.roleRig, rig.route, event.ID))
	notice.ForwardUnconfirmed = forwardUnconfirmed
	if err := rig.client.PublishKeptCopyExpiry(t.Context(), notice); err != nil {
		t.Fatalf("store the expiry notice of event %d: %v", event.ID, err)
	}
	rig.outbox.passKeptExpiries(t.Context(), unfenced{})
}

func (rig *triedRig) requireOwed(t *testing.T, event model.Event) {
	t.Helper()
	if publishedAt(t, rig.database, event.ID) != nil {
		t.Fatalf("event %d ended before its limit", event.ID)
	}
	rig.requireNothingTold(t)
}

func TestARoleMessageEndsAfterItsLimit(t *testing.T) {
	t.Parallel()
	unavailable := rolesend.Answer{Outcome: rolesend.Unavailable}
	refuse := func(reason string) rolesend.Answer { return rolesend.Answer{Outcome: rolesend.Refused, Reason: reason} }
	for _, row := range []struct {
		name, opens, post, event string
		first, rest              rolesend.Answer
	}{
		{"unavailable", notDelivered, "Envoy could not take it", "(`hold_expired`)", unavailable, unavailable},
		{"maybe stored at the first try", mayBeThere, "(`maybe_stored`)", "(`maybe_stored`)",
			rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}, unavailable},
		{"forbidden_caller", notDelivered, "(`forbidden_caller`)", "(`forbidden_caller`)", refuse("forbidden_caller"), refuse("forbidden_caller")},
		{"topic_not_in_project", notDelivered, "(`topic_not_in_project`)", "(`topic_not_in_project`)",
			refuse("topic_not_in_project"), refuse("topic_not_in_project")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTriedRig(t, row.service)
			ends := func(what string, asked func() int) (first time.Time) {
				t.Helper()
				rig.age(t, 2*time.Hour)
				first = rig.now()
				rig.pass(t)
				rig.restart(t)
				rig.pass(t)
				rig.age(t, 71*time.Hour)
				comments := len(undeliveredComments(t, rig.database))
				rig.pass(t)
				if ended := len(undeliveredComments(t, rig.database)) - comments; ended != 0 {
					t.Fatalf("%s ended 71 hours after its first try", what)
				}
				rig.age(t, time.Hour)
				rig.pass(t)
				if sends := asked(); sends != 3 {
					t.Errorf("%s was sent %d times, want 3 and none past its limit", what, sends)
				}
				return first
			}
			for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
				rig.told.tell(row.rest, row.first)
				post := write(t)
				ends("the "+post.kind, func() int { return len(rig.askedFor(post)) })
				rig.requirePostTold(t, post, row.opens, row.post)
			}
			rig.told.tell(row.rest, row.first)
			event := rig.event(t)
			first := ends("the event", func() int { return len(rig.asked(fmt.Sprint(event.ID))) })
			rig.requireEventTold(t, event, first, row.opens, row.event)
		})
	}

	t.Run("the limit passes between the batch's read and its send", func(t *testing.T) {
		t.Parallel()
		rig := newTriedRig(t)
		event := rig.event(t)
		rig.fail()
		first := rig.now()
		rig.pass(t)
		rig.age(t, 72*time.Hour-time.Minute)
		sends := len(rig.told.requests())
		rig.claims.read = func() { rig.ahead.Store(int64(2 * time.Minute)) }
		rig.pass(t)
		if again := len(rig.told.requests()) - sends; again != 0 {
			t.Errorf("the event was sent %d times past its limit, want none", again)
		}
		rig.requireEventTold(t, event, first, notDelivered, failureWords)
	})

	t.Run("a send that could last past the stream's window is not made", func(t *testing.T) {
		t.Parallel()
		rig := newTriedRig(t)
		rig.told.tell(unavailable)
		const inTheMargin = 72*time.Hour - model.RoleSendMargin/2
		for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
			post := write(t)
			rig.pass(t)
			rig.age(t, inTheMargin)
			rig.requirePostTold(t, post, notDelivered, "Envoy could not take it")
		}
		event := rig.event(t)
		first := rig.now()
		rig.pass(t)
		rig.age(t, inTheMargin)
		rig.requireEventTold(t, event, first, notDelivered, "within 72 hours of its first try (`hold_expired`)")
	})

	t.Run("a Retry of the comment's mention is on its way to the role's holder", func(t *testing.T) {
		t.Parallel()
		const holder, past = "s-holder", 73 * time.Hour
		rig := newTriedRig(t)
		rig.exec(t, `update issues set route = $1 where key = $2`, "role:"+rig.route, servedIssue)
		rig.claim(t, rig.route, "s-former", roleresolution.SessionEntry{SelfSubscribed: true})
		rig.fail()
		rig.listener.answer(holder, answersModeRefused)
		comment := createdID(t, "the comment", dispatchAs(t, rig.handler, "POST", "/api/v1/issues/"+servedIssue+"/comments",
			map[string]any{"body": "For the session.", "mentions": []map[string]any{{"target": "session:" + holder}}}))
		event := model.Event{ID: eventOfPost(t, rig.database, "comment.created", comment), Type: "comment.created"}
		first := rig.now()
		rig.pass(t)
		rig.pass(t)
		if len(rig.asked(fmt.Sprint(event.ID))) == 0 {
			t.Fatal("the role's copy was not tried before the Retry")
		}

		rig.claim(t, rig.route, holder, roleresolution.SessionEntry{SelfSubscribed: true})
		rig.listener.answer(holder, answersOutage)
		createdAttempt(t, "the Retry", dispatchAs(t, rig.handler, "POST", "/api/v1/comments/"+comment+"/deliveries",
			map[string]any{"target": "session:" + holder, "delivery": "steer"}))
		rig.pass(t)
		if publishedAt(t, rig.database, event.ID) != nil {
			t.Fatal("the role's copy did not wait for the Retry to the role's holder")
		}
		rig.exec(t, `update event_recipients set first_tried_at = first_tried_at - $2::interval where event_id = $1`, event.ID, past)
		rig.comments = len(undeliveredComments(t, rig.database))
		rig.requireEventTold(t, event, first.Add(-past), notDelivered, failureWords)
	})
}

type recordedTry struct {
	tried, open *time.Time
	reason      *string
	unknown     bool
}

func recordedTries(t *testing.T, database *store.Store, eventID int64, role string) recordedTry {
	t.Helper()
	var row recordedTry
	if err := database.Pool.QueryRow(t.Context(), `
		select first_tried_at, open_try_at, last_try_reason, first_try_unknown from event_recipients
		where event_id = $1 and addressee_kind = 'role' and addressee = $2
	`, eventID, role).Scan(&row.tried, &row.open, &row.reason, &row.unknown); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the tries of event %d for role %s: %v", eventID, role, err)
	}
	return row
}

func requireNoTry(t *testing.T, database *store.Store, eventID int64, role string) {
	t.Helper()
	if row := recordedTries(t, database, eventID, role); row.tried != nil || row.open != nil || row.reason != nil {
		t.Errorf("event %d, which only waited, has the first try %v with the reason %q and the open try %v, want none",
			eventID, row.tried, publishFailure(row.reason), row.open)
	}
}

func (rig *triedRig) requireTried(t *testing.T, event model.Event, first time.Time, reason string) {
	t.Helper()
	row := recordedTries(t, rig.database, event.ID, rig.route)
	if row.tried == nil || row.open != nil || !rig.isAt(*row.tried, first) || !strings.Contains(publishFailure(row.reason), reason) {
		t.Fatalf("event %d has the first try %v with the reason %q and the open try %v, want %v, %q and none",
			event.ID, row.tried, publishFailure(row.reason), row.open, first.Add(-rig.aged), reason)
	}
}

// stopsBeforeItsRecord runs a pass of a process that is gone once its sends have left: none of its tries is closed.
func (rig *triedRig) stopsBeforeItsRecord(t *testing.T, pass func()) {
	t.Helper()
	rig.exec(t, `
		create function refuse_the_record() returns trigger language plpgsql as $$ begin raise exception 'the process is gone'; end $$;
		create trigger refuse_the_record before update on event_recipients for each row
		when (old.open_try_at is not null and new.open_try_at is null) execute function refuse_the_record()
	`)
	sends := len(rig.told.requests())
	pass()
	if made := len(rig.told.requests()) - sends; made != 1 {
		t.Fatalf("the pass sent the role %d copies before its process was gone, want one", made)
	}
	rig.exec(t, `
		drop trigger refuse_the_record on event_recipients;
		drop function refuse_the_record()
	`)
	rig.restart(t)
}

func TestABatchOpensATryForEachRoleThatItSendsTo(t *testing.T) {
	t.Parallel()
	rig := newTriedRig(t)
	tracer := &statementTracer{}
	deps := rig.outbox.deps
	deps.Store = tracedStore(t, rig.database, tracer)
	rig.outbox = holding(t, deps)
	openings := func() int { return len(tracer.matching("open_try_at = excluded.open_try_at")) }

	plain := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(servedIssue), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.IssueEventPayload{Issue: model.Issue{Title: "An issue"}},
	})
	rig.pass(t)
	if publishedAt(t, rig.database, plain.ID) == nil || openings() != 0 {
		t.Fatalf("the batch of an event for no role opened tries %d times, want it published with none", openings())
	}

	sent, held := rig.event(t), rig.event(t)
	rig.exec(t, `update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1`, held.ID)
	sender := rig.outbox.deps.RoleSender
	var during recordedTry
	rig.outbox.deps.RoleSender = sendsRoles(func(request rolesend.Request) rolesend.Answer {
		during = recordedTries(t, rig.database, sent.ID, rig.route)
		return sender.Send(t.Context(), request)
	})
	rig.fail()
	first := rig.now()
	rig.outbox.scan(t.Context(), unfenced{})
	if openings() != 1 {
		t.Errorf("the batch opened its tries in %d statements, want one", openings())
	}
	if during.tried == nil || during.open == nil || !rig.isAt(*during.tried, first) || !during.open.Equal(*during.tried) {
		t.Errorf("at its send the event has the first try %v and the open try %v, want both at %v", during.tried, during.open, first)
	}
	rig.requireTried(t, sent, first, failure)
	requireNoTry(t, rig.database, held.ID, rig.route)
}

func TestTheFirstTryIsWrittenOnce(t *testing.T) {
	t.Parallel()

	for _, atCommit := range []bool{false, true} {
		for _, failedElsewhere := range []bool{false, true} {
			for _, end := range []string{"age", "first refusal", "its notice"} {
				t.Run(fmt.Sprintf("record at commit %t, another destination failed %t, %s", atCommit, failedElsewhere, end), func(t *testing.T) {
					t.Parallel()
					rig := newTriedRig(t)
					if atCommit {
						rig.broker.RecordRecipients()
					}
					event := rig.event(t)
					first := rig.now()
					if failedElsewhere {
						rig.bus.topic = errTopicTakesNothing
					}
					switch end {
					case "age":
						rig.fail()
						rig.pass(t)
						rig.bus.topic = nil
						rig.age(t, 73*time.Hour)
						rig.pass(t)
					case "first refusal":
						rig.told.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "bad_request"})
						rig.pass(t)
						rig.bus.topic = nil
						rig.pass(t)
					case "its notice":
						rig.keep()
						rig.pass(t)
						rig.bus.topic = nil
						rig.pass(t)
						rig.expireNewest(t, event, false)
					}
					rig.requireEventTold(t, event, first, notDelivered)
				})
			}
		}
		t.Run(fmt.Sprintf("record at commit %t, an earlier attempt without a row", atCommit), func(t *testing.T) {
			t.Parallel()
			rig := newTriedRig(t)
			if atCommit {
				rig.broker.RecordRecipients()
			}
			event := rig.event(t)
			rig.exec(t, `delete from event_recipients where event_id = $1`, event.ID)
			rig.exec(t, `delete from event_recipients_written where event_id = $1`, event.ID)
			rig.exec(t, `update event_delivery_state set attempt_count = 1 where id = $1`, event.ID)
			rig.fail()
			rig.pass(t)
			rig.age(t, 73*time.Hour)
			rig.pass(t)
			rig.requireEventTold(t, event, time.Time{}, mayBeThere, lookFirst)
		})
	}

	t.Run("another record changes the event after the batch read", func(t *testing.T) {
		t.Parallel()
		rig := newTriedRig(t)
		event := rig.event(t)
		var changed atomic.Bool
		rig.claims.read = func() {
			if changed.CompareAndSwap(false, true) {
				rig.exec(t, `update event_delivery_state set attempt_count = 1 where id = $1`, event.ID)
			}
		}
		rig.fail()
		first := rig.now()
		rig.pass(t)
		if !changed.Load() {
			t.Fatal("the batch made no holder read")
		}
		rig.age(t, 73*time.Hour)
		rig.pass(t)
		rig.requireEventTold(t, event, first, notDelivered)
	})

	t.Run("later tries change the reason alone, and no doubt", func(t *testing.T) {
		t.Parallel()
		rig := newTriedRig(t)
		event := rig.event(t)
		first := rig.now()
		for _, step := range []struct {
			answer rolesend.Answer
			want   string
		}{
			{rolesend.Answer{Outcome: rolesend.Refused, Reason: "forbidden_caller"}, "forbidden_caller"},
			{rolesend.Answer{Outcome: rolesend.Unavailable}, "none"},
			{rolesend.Answer{Outcome: rolesend.Refused, Reason: "topic_not_in_project"}, "topic_not_in_project"},
			{rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}, rolesend.MaybeStored},
			{rolesend.Answer{Outcome: rolesend.Refused, Reason: "forbidden_caller"}, rolesend.MaybeStored},
		} {
			rig.told.tell(step.answer)
			rig.pass(t)
			rig.requireTried(t, event, first, step.want)
			rig.age(t, time.Hour)
		}
	})

	t.Run("the publisher hold goes while the copy is on its way", func(t *testing.T) {
		t.Parallel()
		rig := newTriedRig(t)
		event := rig.event(t)
		sender := rig.outbox.deps.RoleSender
		rig.outbox.deps.RoleSender = sendsRoles(func(request rolesend.Request) rolesend.Answer {
			holdRow(t, rig.database, uuid.New())
			return sender.Send(t.Context(), request)
		})
		rig.fail()
		first := rig.now()
		rig.pass(t)
		rig.requireTried(t, event, first, failure)
		rig.restart(t)
		rig.outbox.deps.RoleSender = sender
		rig.age(t, 73*time.Hour)
		rig.pass(t)
		rig.requireEventTold(t, event, first, notDelivered, failureWords)
	})

	for _, row := range []struct {
		name      string
		answer    rolesend.Answer
		recorded  bool
		published bool
	}{
		{"answered stored", rolesend.Answer{Outcome: rolesend.Stored}, false, false},
		{"answered stored, with its recipients written at the commit", rolesend.Answer{Outcome: rolesend.Stored}, true, false},
		{"answered delivered", rolesend.Answer{Outcome: rolesend.Delivered, Holder: "s-holder"}, false, true},
	} {
		t.Run("the publisher hold goes to another process before the record of a copy, "+row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTriedRig(t)
			if row.recorded {
				rig.broker.RecordRecipients()
			}
			event := rig.event(t)
			rig.told.tell(row.answer)
			sender := rig.outbox.deps.RoleSender
			rig.outbox.deps.RoleSender = sendsRoles(func(request rolesend.Request) rolesend.Answer {
				holdRow(t, rig.database, uuid.New())
				return sender.Send(t.Context(), request)
			})
			rig.pass(t)
			if at := readEventRow(t, rig.database, event.ID).publishedAt; (at != nil) != row.published {
				t.Fatalf("after the late record the event is published at %v, want published %t", at, row.published)
			}
			if row.published {
				return
			}
			if tries := recordedTries(t, rig.database, event.ID, rig.route); tries.open == nil {
				t.Error("the late record closed the try of a copy that it does not count")
			}
			rig.restart(t)
			rig.outbox.deps.RoleSender = sender
			rig.pass(t)
			asked := rig.asked(fmt.Sprint(event.ID))
			if len(asked) != 2 || asked[0].PublicationID != asked[1].PublicationID || readEventRow(t, rig.database, event.ID).publishedAt == nil {
				t.Errorf("the next holder's pass made the sends %+v, want the copy again under its publication id, and the event published", asked)
			}
		})
	}

	for _, answer := range []rolesend.Answer{{Outcome: rolesend.NotSent}, {Outcome: rolesend.Refused, Reason: failure}} {
		t.Run("the next holder opens its own try before a batch's late record, answered "+string(answer.Outcome), func(t *testing.T) {
			t.Parallel()
			rig := newTriedRig(t)
			event := rig.event(t)
			var opened time.Time
			rig.outbox.deps.RoleSender = sendsRoles(func(rolesend.Request) rolesend.Answer {
				holdRow(t, rig.database, uuid.New())
				if err := rig.database.Pool.QueryRow(t.Context(), `
					update event_recipients set open_try_at = clock_timestamp() where event_id = $1 and open_try_at is not null returning open_try_at
				`, event.ID).Scan(&opened); err != nil {
					t.Errorf("open the next holder's try: %v", err)
				}
				return answer
			})
			first := rig.now()
			rig.pass(t)
			row := recordedTries(t, rig.database, event.ID, rig.route)
			if row.open == nil || !row.open.Equal(opened) {
				t.Errorf("after the late record the next holder's try is open at %v, want %v", row.open, opened)
			}
			if row.tried == nil || !rig.isAt(*row.tried, first) {
				t.Errorf("after the late record the first try is %v, want %v", row.tried, first)
			}
		})
	}

	for _, row := range []struct {
		name  string
		first func(t *testing.T, rig *triedRig, later model.Event)
	}{
		{"behind an earlier event, then the limit", func(t *testing.T, rig *triedRig, later model.Event) {
			rig.told.tell(rolesend.Answer{Outcome: rolesend.Unavailable})
			rig.pass(t)
			if attempts, _, reached := eventState(t, rig.database, later.ID); attempts != 0 || len(reached) == 0 || len(rig.asked(fmt.Sprint(later.ID))) != 0 {
				t.Fatalf("the later event counts %d attempts, reached %q and was sent %d times to the role, want its topic reached and no try",
					attempts, reached, len(rig.asked(fmt.Sprint(later.ID))))
			}
		}},
		{"only read behind an earlier event, then the limit", func(t *testing.T, rig *triedRig, later model.Event) {
			rig.told.tell(rolesend.Answer{Outcome: rolesend.Unavailable})
			rig.exec(t, `update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1`, later.ID)
			rig.outbox.scan(t.Context(), unfenced{})
			if owed, _, _, _ := eventRecord(t, rig.database, later.ID); len(owed) == 0 || slices.Contains(owed, "<null>") {
				t.Fatalf("the batch that only read the later event recorded that it owes %q, want its keys", owed)
			}
		}},
		{"unsent behind an earlier event as the process stops, then the limit", func(t *testing.T, rig *triedRig, later model.Event) {
			process, stop := context.WithCancel(t.Context())
			sender := rig.outbox.deps.RoleSender
			rig.bus.topics = make(chan string, 8)
			rig.outbox.deps.RoleSender = sendsRoles(func(request rolesend.Request) rolesend.Answer {
				if request.Envelope.SourceEventID == fmt.Sprint(later.ID) {
					t.Error("the later event was sent to the role after the process stopped")
				}
				for sent := ""; sent != fmt.Sprint(later.ID); {
					sent = testwait.Receive(t, "the later event's topic send to be answered", rig.bus.topics)
				}
				stop()
				return rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
			})
			rig.outbox.scan(process, unfenced{})
			rig.outbox.deps.RoleSender, rig.bus.topics = sender, nil
			if attempts, _, reached := eventState(t, rig.database, later.ID); attempts != 0 || len(reached) == 0 {
				t.Fatalf("the later event counts %d attempts and reached %q, want its topic reached and no try counted", attempts, reached)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTriedRig(t)
			earlier, later := rig.event(t), rig.event(t)
			row.first(t, rig, later)
			requireNoTry(t, rig.database, later.ID, rig.route)
			rig.age(t, time.Hour)
			rig.told.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: failure}, rolesend.Answer{Outcome: rolesend.Stored})
			first := rig.now()
			rig.pass(t)
			if publishedAt(t, rig.database, earlier.ID) == nil {
				t.Fatal("the earlier event is still owed")
			}
			rig.age(t, 73*time.Hour)
			rig.pass(t)
			rig.requireEventTold(t, later, first, notDelivered, failureWords)
		})
	}

	t.Run("a mention on its way", func(t *testing.T) {
		t.Parallel()
		rig := newTriedRig(t)
		const holder = "s-holder"
		rig.exec(t, `update issues set route = $1 where key = $2`, "role:"+rig.route, servedIssue)
		rig.claim(t, rig.route, holder, roleresolution.SessionEntry{SelfSubscribed: true})
		rig.listener.answer(holder, answersOutage)
		comment := createdID(t, "the comment", dispatchAs(t, rig.handler, "POST", "/api/v1/issues/"+servedIssue+"/comments",
			map[string]any{"body": "For the session.", "mentions": []map[string]any{{"target": "session:" + holder}}}))
		event := eventOfPost(t, rig.database, "comment.created", comment)
		rig.pass(t)
		if publishedAt(t, rig.database, event) != nil {
			t.Fatal("the role's copy did not wait for the mention of the role's holder")
		}
		requireNoTry(t, rig.database, event, rig.route)
	})

	t.Run("no controller", func(t *testing.T) {
		t.Parallel()
		rig := newTriedRig(t)
		rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
		rig.told.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.SessionStopped})
		feed := appendFeedCopy(t, rig.roleRig, model.Actor{Kind: "user", ID: "alice"})
		rig.pass(t)
		rig.requireOwed(t, feed)
		requireNoTry(t, rig.database, feed.ID, feedRole)
	})

	for name, change := range map[string][]string{
		"an event with no row": {`delete from event_recipients where event_id = $1`, `delete from event_recipients_written where event_id = $1`,
			`update event_delivery_state set attempt_count = 1 where id = $1`},
		"an older build's row": {`update event_recipients set first_try_unknown = true where event_id = $1`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newTriedRig(t)
			rig.broker.RecordRecipients()
			event := rig.event(t)
			for _, statement := range change {
				rig.exec(t, statement, event.ID)
			}
			rig.fail()
			first := rig.now()
			rig.pass(t)
			rig.requireTried(t, event, first, failure)
			rig.age(t, 71*time.Hour)
			rig.pass(t)
			rig.requireOwed(t, event)
			rig.requireTried(t, event, first, failure)
			rig.age(t, 61*time.Minute)
			rig.pass(t)
			rig.requireEventTold(t, event, time.Time{}, mayBeThere, lookFirst)
		})
	}

}

func TestAnEarlierDoubtReachesTheComment(t *testing.T) {
	t.Parallel()
	doubt := []string{mayBeThere, "Envoy did not confirm whether a copy arrived", lookFirst}
	for _, row := range []struct {
		name string
		end  func(t *testing.T, rig *triedRig, event model.Event)
		says []string
	}{
		{"the notice doubts it", func(t *testing.T, rig *triedRig, event model.Event) {
			rig.keep()
			rig.pass(t)
			rig.expireNewest(t, event, true)
		}, append(doubt, keptForItsHour)},
		{"a first try with a lost answer, then the limit", func(t *testing.T, rig *triedRig, _ model.Event) {
			rig.lose()
			rig.pass(t)
			rig.fail()
			rig.pass(t)
			rig.age(t, 73*time.Hour)
			rig.pass(t)
		}, doubt},
		{"a first try with a lost answer, then a stored copy and its notice", func(t *testing.T, rig *triedRig, event model.Event) {
			rig.lose()
			rig.pass(t)
			rig.keep()
			rig.pass(t)
			rig.expireNewest(t, event, false)
		}, append(doubt, keptForItsHour)},
		{"a first try with a lost answer, then a refusal", func(t *testing.T, rig *triedRig, _ model.Event) {
			rig.lose()
			rig.pass(t)
			rig.told.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"})
			rig.pass(t)
		}, append(doubt, "(`key_taken`)")},
		{"no lost answer, then the limit", func(t *testing.T, rig *triedRig, event model.Event) {
			rig.fail()
			rig.pass(t)
			rig.age(t, 73*time.Hour)
			rig.pass(t)
			rig.requireCause(t, event, failure)
		}, []string{notDelivered, failureWords, tellHolder}},
		{"a process that stops between its first send and its record, then the notice", func(t *testing.T, rig *triedRig, event model.Event) {
			rig.keep()
			rig.stopsBeforeItsRecord(t, func() { rig.pass(t) })
			rig.requireOwed(t, event)
			rig.age(t, 3*time.Hour)
			rig.pass(t)
			rig.expireNewest(t, event, false)
		}, append(doubt, keptForItsHour)},
		{"a process that stops between its first send and its record, then the limit", func(t *testing.T, rig *triedRig, event model.Event) {
			rig.fail()
			rig.stopsBeforeItsRecord(t, func() { rig.pass(t) })
			rig.requireOwed(t, event)
			rig.age(t, 73*time.Hour)
			rig.pass(t)
		}, doubt},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTriedRig(t)
			event := rig.event(t)
			first := rig.now()
			row.end(t, rig, event)
			rig.requireEventTold(t, event, first, row.says...)
		})
	}
}

func TestTheFirstTryOutlivesTheRecipientsDeletion(t *testing.T) {
	t.Parallel()
	rig := newTriedRig(t)
	rig.broker.RecordRecipients()
	tried, unknown, waited := rig.event(t), rig.event(t), rig.event(t)
	rig.exec(t, `update event_recipients set first_try_unknown = true where event_id = $1`, unknown.ID)
	rig.fail()
	first := rig.now()
	rig.pass(t)
	rig.age(t, 26*time.Hour)
	rig.keep()
	kept := rig.now()
	rig.pass(t)
	rig.exec(t, `
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select id, 'session', 's-follower', 'follower', 99, false, true, created_at from events where id = $1
	`, tried.ID)

	deleteUnlistedRecipients(t, rig.database)

	var sessions int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from event_recipients where addressee_kind = 'session'`).Scan(&sessions); err != nil {
		t.Fatalf("count the sessions' rows: %v", err)
	}
	if sessions != 0 {
		t.Errorf("the pass kept %d rows of sessions, want none", sessions)
	}
	for _, row := range []struct {
		event model.Event
		first time.Time
		says  string
		why   string
	}{
		{tried, first, notDelivered, keptForItsHour},
		{unknown, time.Time{}, mayBeThere, lookFirst},
		{waited, kept, notDelivered, keptForItsHour},
	} {
		rig.expireNewest(t, row.event, false)
		rig.requireEventTold(t, row.event, row.first, row.says, row.why)
	}
}

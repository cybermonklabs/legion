package outbox

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func passIntents(t *testing.T, box *Outbox) {
	t.Helper()
	if _, failed, fenced, _ := box.relayDueIntents(context.Background(), unfenced{}, false); failed || fenced {
		t.Fatalf("the intent pass failed=%v fenced=%v", failed, fenced)
	}
}

// writeForThePass writes a direct message whose event is published, so that the intent pass is what sends it.
func (rig *relayRig) writeForThePass(t *testing.T, session, body string) model.DeliveryIntent {
	t.Helper()
	post := rig.directMessage(t, session, body)
	if _, err := rig.database.Pool.Exec(context.Background(), `update events set published_at = now() where id = $1`,
		eventOfPost(t, rig.database, "message.created", post)); err != nil {
		t.Fatalf("publish the event of %q: %v", body, err)
	}
	return requireCommittedIntents(t, rig.database, post, 1)[0]
}

// letTimePass moves each time that the intents hold back by passed, which is how the database's clock moved on by it reads
// them, and makes them due.
func letTimePass(t *testing.T, database *store.Store, passed time.Duration, intents ...model.DeliveryIntent) {
	t.Helper()
	for _, intent := range intents {
		if _, err := database.Pool.Exec(context.Background(), `
			update delivery_intents
			set created_at = created_at - make_interval(secs => $2), first_tried_at = first_tried_at - make_interval(secs => $2),
			    unanswered_since = unanswered_since - make_interval(secs => $2), retry_from = retry_from - make_interval(secs => $2),
			    next_attempt_at = now()
			where id = $1`, intent.ID, passed.Seconds()); err != nil {
			t.Fatalf("let %s pass for the delivery intent %s: %v", passed, intent.ID, err)
		}
	}
}

// twoUnansweredPosts are two messages to one session, the first tried by a listener that says that an answer is missing, and
// the second behind it.
func twoUnansweredPosts(t *testing.T, session string) (*relayRig, *Outbox, []model.DeliveryIntent) {
	t.Helper()
	rig := newRelayRig(t, newStandInListener(t, map[string]string{session: answersUnanswered}, nil))
	intents := []model.DeliveryIntent{
		rig.writeForThePass(t, session, session+", the first message."),
		rig.writeForThePass(t, session, session+", the message behind it."),
	}
	box := holding(t, rig.deps(t))
	// A try leaves out a row that another relay holds at that moment, and the next one takes it.
	waitFor(t, "the wait to take in both messages", func() bool {
		dueIntent(t, rig.database, intents[0].ID)
		passIntents(t, box)
		return intentByID(t, rig.database, intents[0].ID).UnansweredSince != nil && intentByID(t, rig.database, intents[1].ID).UnansweredSince != nil
	})
	return rig, box, intents
}

// Controls: count the wait in RetryAge or in intentPastBoundOf, and both messages fail after the week; pause the first one
// alone, and the second fails.
func TestAMissingAnswerTakesNothingFromAPostsDay(t *testing.T) {
	t.Parallel()
	const session = "s-unanswered"
	rig, box, intents := twoUnansweredPosts(t, session)
	letTimePass(t, rig.database, 7*24*time.Hour, intents...)
	tried := len(rig.listener.sendsUnder(intents[0].DedupeID))
	passIntents(t, box)
	for index, intent := range intents {
		if held := intentByID(t, rig.database, intent.ID); held.State != model.IntentPending {
			t.Fatalf("after a week without an answer message %d's intent reads %+v, want it pending", index+1, held)
		}
	}
	if sends := rig.listener.sendsUnder(intents[0].DedupeID); len(sends) != tried+1 || len(sendsAnsweredOtherThan(sends, sendUnanswered)) != 0 {
		t.Fatalf("the first message's sends are %v, want one more after the week, unanswered as the %d before", sends, tried)
	}
	if sends := rig.listener.sendsUnder(intents[1].DedupeID); len(sends) != 0 {
		t.Fatalf("the message behind it was sent before it: %v", sends)
	}

	rig.listener.answer(session, answersStored)
	letTimePass(t, rig.database, 0, intents...)
	passIntents(t, box)
	rig.requireSentInOrder(t, session, intents)
}

// Control: leave retry_from as it is when a wait ends, and the outage finds the week used up and ends the post at once.
func TestAnOutageAfterAMissingAnswerHasTheRestOfTheDay(t *testing.T) {
	t.Parallel()
	const session = "s-unanswered-outage"
	rig, box, intents := twoUnansweredPosts(t, session)
	letTimePass(t, rig.database, 7*24*time.Hour, intents...)
	rig.listener.answer(session, answersOutage)
	passIntents(t, box)
	first := intentByID(t, rig.database, intents[0].ID)
	if age := first.RetryAge(time.Now()); first.State != model.IntentPending || first.UnansweredSince != nil || age > time.Hour {
		t.Fatalf("an outage right after the wait leaves the intent %+v with %s of its day used, want it pending with next to none", first, age)
	}
	if behind := intentByID(t, rig.database, intents[1].ID); behind.State != model.IntentPending {
		t.Fatalf("the message behind it reads %+v, want it pending", behind)
	}

	tried := len(rig.listener.sendsUnder(first.DedupeID))
	letTimePass(t, rig.database, model.IntentMaxRetryAge, first)
	passIntents(t, box)
	given := intentByID(t, rig.database, first.ID)
	if given.State != model.IntentFailed || given.LastError == nil || !strings.Contains(*given.LastError, "service starting") {
		t.Fatalf("a day of outage after the wait leaves the intent %+v (last error %v), want it failed with the listener's last answer", given, given.LastError)
	}
	if sends := rig.listener.sendsUnder(first.DedupeID); len(sends) != tried {
		t.Fatalf("the intent past its day was sent again: %v", sends)
	}
}

// A post that nobody can judge yet holds back none behind it: not in the pass or the batch that tries it, not in a later pass,
// and not by its event. Controls: release its turn as not sent (relayWithTurn), answer its event with a failure
// (relayIntentDestination), or leave undecided out of earlierUnreadIntentSQL.
func TestAnUndecidedPostHoldsBackNoneBehindIt(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"event batch", "intent pass"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			const session = "s-undecided"
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			write := func(body string) model.DeliveryIntent {
				return requireCommittedIntents(t, rig.database, rig.directMessage(t, session, body), 1)[0]
			}
			if path == "intent pass" {
				write = func(body string) model.DeliveryIntent { return rig.writeForThePass(t, session, body) }
			}
			undecided, behind := write("A message that nobody can judge yet."), write("The message behind it.")

			var decided atomic.Bool
			deps := rig.deps(t)
			deps.Intents = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
				if intent.ID != undecided.ID || decided.Load() {
					return rig.relay(ctx, intent, turn, fence)
				}
				if err := turn.Await(ctx); err != nil {
					return model.IntentOutcome{}, err
				}
				_, err := rig.database.Pool.Exec(ctx, `
					update delivery_intents
					set attempt_count = attempt_count + 1, next_attempt_at = now() + interval '1 hour', unanswered_since = now(), undecided = true
					where id = $1`, intent.ID)
				return model.IntentOutcome{Retry: true, Undecided: true, Error: "nobody can say yet"}, err
			}
			box := holding(t, deps)
			if path == "event batch" {
				if end := box.scan(context.Background(), unfenced{}); end.failed || end.fenced || end.natsLost {
					t.Fatalf("the event scan ended %+v", end)
				}
			} else {
				passIntents(t, box)
			}
			requireSent := func(intent model.DeliveryIntent, what string) {
				t.Helper()
				if got := intentByID(t, rig.database, intent.ID); got.State != model.IntentSent {
					t.Fatalf("%s reads %+v, want it sent", what, got)
				}
			}
			requireSent(behind, "the message behind the undecided one")
			if waits := intentByID(t, rig.database, undecided.ID); waits.State != model.IntentPending || !waits.Undecided {
				t.Fatalf("the undecided message's intent reads %+v, want it pending and undecided", waits)
			}
			var unpublished int
			if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from events where type = 'message.created' and published_at is null`).Scan(&unpublished); err != nil || unpublished != 0 {
				t.Fatalf("%d events of the messages are unpublished (%v), want none held by the undecided message", unpublished, err)
			}

			later := rig.writeForThePass(t, session, "A message written while the first one waits.")
			passIntents(t, box)
			requireSent(later, "the message written while the undecided one waits")

			decided.Store(true)
			dueIntent(t, rig.database, undecided.ID)
			passIntents(t, box)
			requireSent(undecided, "the message that can be judged now")
			for index, intent := range []model.DeliveryIntent{undecided, behind, later} {
				if sends := listener.sendsUnder(intent.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
					t.Fatalf("message %d's sends are %v, want one, stored", index+1, sends)
				}
			}
		})
	}
}

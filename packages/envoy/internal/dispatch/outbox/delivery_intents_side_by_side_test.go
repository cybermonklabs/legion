package outbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestASessionsIntentsRelaySideBySideAndReachItInOrder: the intents bound for one session relay
// side by side, up to four at once, and their listener sends still go one after another, in the
// order of their writes. Six posts to s-side are written before the outbox runs, so one read holds
// them all, and the stand-in holds the listener's send of the first. While it is held, intents 2, 3
// and 4 are claimed for their sends (claimed_at moves past the claim the write made), intents 5 and
// 6 are not, and the listener has taken no send but the first. The hold is released inside the
// listener's call window (dispatchenvoy.CallWindow), past which the relay gives the send up and
// backs its intent off; a relay that waits for the whole relay before it reaches that window first.
// Once the hold is released every intent settles sent, and s-side's subject holds the six sends in
// the order of their writes, each once. A direct message has no owner, so its intent is relayed by
// the intent pass, on the session's lane (relayIntentLane); a comment's mention is relayed by its
// event's batch, on the session's chain (sendChains). Both relay the session's intents this way.
func TestASessionsIntentsRelaySideBySideAndReachItInOrder(t *testing.T) {
	t.Parallel()
	const session = "s-side"
	for _, row := range []struct {
		name string
		// post writes the number'th post to s-side through rig's API server and answers its id.
		post func(t *testing.T, rig *relayRig, number int) string
	}{
		{
			name: "direct messages, which the intent pass relays on the session's lane",
			post: func(t *testing.T, rig *relayRig, number int) string {
				return rig.directMessage(t, session, fmt.Sprintf("s-side, direct message %d.", number))
			},
		},
		{
			name: "comments mentioning the session, which their batch relays on the session's chain",
			post: func(t *testing.T, rig *relayRig, number int) string {
				return rig.mention(t, fmt.Sprintf("s-side, comment %d.", number), nil, "session:"+session)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			intents := make([]model.DeliveryIntent, 6)
			for index := range intents {
				intents[index] = requireCommittedIntents(t, rig.database, row.post(t, rig, index+1), 1)[0]
			}
			release := listener.hold(t, intents[0].DedupeID)
			rig.runRelay(t, nil)

			waitFor(t, "the first intent's send held at the listener", func() bool {
				sends := listener.sendsUnder(intents[0].DedupeID)
				return len(sends) == 1 && sends[0].answered == sendHeld
			})
			claimed := func(intent model.DeliveryIntent) bool {
				held := intentByID(t, rig.database, intent.ID)
				return held.ClaimedAt != nil && held.ClaimedAt.After(*intent.ClaimedAt)
			}
			waitFor(t, "intents 2, 3 and 4 claimed for their sends while the first send is held, or the first send given up", func() bool {
				if intentByID(t, rig.database, intents[0].ID).AttemptCount > 0 {
					return true
				}
				for _, intent := range intents[1:4] {
					if !claimed(intent) {
						return false
					}
				}
				return true
			})
			if first := intentByID(t, rig.database, intents[0].ID); first.AttemptCount > 0 {
				t.Fatalf("the first send was held past the listener's call window (%s) and its intent backed off (%+v) before intents 2, 3 and 4 "+
					"were claimed: they waited for its whole relay rather than relaying beside it", dispatchenvoy.CallWindow, first)
			}
			for index, intent := range intents[4:] {
				if claimed(intent) {
					t.Fatalf("intent %d (%+v) was claimed while four intents of %s were relaying, want at most four at once",
						index+5, intentByID(t, rig.database, intent.ID), session)
				}
			}
			if sends := listener.allSends(); len(sends) != 1 || sends[0].key != intents[0].DedupeID {
				t.Fatalf("while the first send is held the listener took %v, want that send alone: "+
					"the sends to one session go one after another, in the order of the writes", sends)
			}

			release()
			for _, intent := range intents {
				awaitIntentSettled(t, rig.database, intent.ID)
			}
			rig.requireSentInOrder(t, session, intents)
		})
	}
}

// TestASendThatWillBeRetriedStopsTheSendsBehindIt: a send the relay will try again stops the sends
// of the intents behind it on the same key, even those already relaying beside it: they make no
// send, count no failure and stay pending, so a later send never reaches the session before an
// earlier one (dispatch://INFRA-7343, R2). They also leave their attempts as they found them,
// taking back the session a prepare pinned or the resolution a mention's relay recorded, so the
// next try of each reaches whom it would have reached had it never started: a role's holder at
// delivery, not the holder when it stopped (R2, D1). Three posts to s-stop, whose sends the
// stand-in answers 503 (a transport failure the relay retries), are written before the outbox
// runs, which rests on a timer clock nothing moves but the test: three comments mentioning s-stop,
// or three issue messages to r-stop, a role s-stop holds. Each post's intent is a destination of
// its event on the issue's chain to s-stop, so the batch relays the second and the third beside
// the first. The first post's send is taken and its intent backed off; the listener takes no send
// under the second or the third post's key, both intents are pending with no try counted, and
// neither attempt names a session or a resolve error. Once the stand-in takes sends and the
// intents are due, s-stop's subject holds the three in order, each once.
func TestASendThatWillBeRetriedStopsTheSendsBehindIt(t *testing.T) {
	t.Parallel()
	const session, role = "s-stop", "r-stop"
	for _, row := range []struct {
		name string
		// post writes the number'th post to s-stop through rig's API server and answers its id.
		post func(t *testing.T, rig *relayRig, number int) string
		// recorded is what the attempt of intent records of a resolution, "" where it records none.
		recorded func(t *testing.T, rig *relayRig, intent model.DeliveryIntent) string
	}{
		{
			name: "comments mentioning the session",
			post: func(t *testing.T, rig *relayRig, number int) string {
				return rig.mention(t, fmt.Sprintf("s-stop, mention %d.", number), nil, "session:"+session)
			},
			recorded: func(t *testing.T, rig *relayRig, intent model.DeliveryIntent) string {
				var recorded string
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select concat_ws(', ', 'session ' || session_id, 'resolve error ' || resolve_error)
					from comment_deliveries
					where comment_id = $1 and target = $2 and attempt = $3
				`, intent.PostID, intent.Target, intent.Attempt).Scan(&recorded); err != nil {
					t.Fatalf("read attempt %d of %s's mention of %s: %v", intent.Attempt, intent.PostID, intent.Target, err)
				}
				return recorded
			},
		},
		{
			name: "issue messages to a role the session holds",
			post: func(t *testing.T, rig *relayRig, number int) string {
				return createdID(t, fmt.Sprintf("the message %d to role:%s", number, role),
					dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/messages",
						map[string]any{"body": fmt.Sprintf("r-stop, message %d.", number), "target": "role:" + role, "delivery": "steer"}))
			},
			recorded: func(t *testing.T, rig *relayRig, intent model.DeliveryIntent) string {
				if pinned := *messageAttempt(t, rig.database, intent.PostID, intent.Attempt).sessionID; pinned != "" {
					return "session " + pinned
				}
				return ""
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, map[string]string{session: answersOutage}, map[string]string{role: session})
			rig := newRelayRig(t, listener)
			intents := make([]model.DeliveryIntent, 3)
			for index := range intents {
				intents[index] = requireCommittedIntents(t, rig.database, row.post(t, rig, index+1), 1)[0]
			}
			timers := clocktest.New(time.Time{})
			_, atRest := rig.runRelay(t, timers)

			awaitFailedTry(t, rig.database, intents[0].ID, 1)
			atRest("the holder resting with the first post backed off")
			if sends := listener.sendsUnder(intents[0].DedupeID); len(sends) != 1 || sends[0].answered != sendOutage {
				t.Fatalf("the listener took %v under the first post's key, want its one send, answered with the outage", sends)
			}
			for index, intent := range intents[1:] {
				if sends := listener.sendsUnder(intent.DedupeID); len(sends) > 0 {
					t.Fatalf("the listener took %v under post %d's key while the first post's send was to be retried, want none: "+
						"a later send would reach %s before the earlier one", sends, index+2, session)
				}
				if held := intentByID(t, rig.database, intent.ID); held.State != model.IntentPending || held.AttemptCount != 0 ||
					held.LastError != nil || held.NextAttemptAt != nil {
					t.Fatalf("post %d's intent reads %+v behind the first post's retried send, want it pending with no try counted",
						index+2, held)
				}
				if recorded := row.recorded(t, rig, intent); recorded != "" {
					t.Fatalf("post %d's attempt records %s behind the first post's retried send, want no session and no resolve error: "+
						"a relay its turn stopped leaves its attempt as it found it, so its next try reaches whom it would have reached",
						index+2, recorded)
				}
			}

			listener.answer(session, answersStored)
			for _, intent := range intents {
				dueIntent(t, rig.database, intent.ID)
			}
			awaitFiring(t, timers, "the three posts settled once the listener takes sends", func() bool {
				for _, intent := range intents {
					if intentByID(t, rig.database, intent.ID).State == model.IntentPending {
						return false
					}
				}
				return true
			})
			rig.requireSentInOrder(t, session, intents)
		})
	}
}

// TestAClaimRenewedWhileARelayWaitsForItsTurnLeavesItTheRelays: the outbox renews the claim of
// every pending intent older than intentClaimRenewEvery, on its attempt and on the intent alike
// (renewPendingIntentClaims), and a relay's wait for its turn and its send can together last
// longer than that. A message to a session the listener has no record of, past the listener's
// take-over window, is queued by the relay itself once it has taken its claim again
// (renewMessageIntentClaim, queueForUnknownSession). That write takes the attempt while it
// carries the intent's own claim, renewed or not, so the relay still queues the message rather
// than reading its claim lost and settling it failed with nothing queued (dispatch://INFRA-7343,
// Decision 1). Two issue messages are written before the outbox runs: the first to r-gone, a role
// s-gone holds, whose send the stand-in holds, and the second to s-gone itself, of which the
// stand-in's registry has no record. Each is its event's intent on the issue's chain to s-gone,
// so the batch relays the second beside the first. Once the second has pinned s-gone on its
// attempt (its prepare) and waits for its turn, both claims are aged past the renewal's age and
// the outbox's renewal renews them. Released, the first is sent to s-gone, and the second is
// queued for s-gone by Dispatch, once, under the key of the listener's send.
func TestAClaimRenewedWhileARelayWaitsForItsTurnLeavesItTheRelays(t *testing.T) {
	t.Parallel()
	const session, role = "s-gone", "r-gone"
	// The stand-in knows no session s-gone - its registry answers 404, no live session - and
	// names it r-gone's holder, live.
	listener := newStandInListener(t, nil, map[string]string{role: session})
	queued := api.NewAgentPublishRecorder()
	rig := newRelayRig(t, listener, func(input *api.DepsInput) {
		input.AgentPublisher = queued

		input.ListenerTakeoverWindow = time.Millisecond
	})

	intents := make([]model.DeliveryIntent, 2)
	ids := make([]string, len(intents))
	for index, target := range []string{"role:" + role, "session:" + session} {
		message := createdID(t, fmt.Sprintf("the message %d to %s", index+1, target),
			dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/messages",
				map[string]any{"body": fmt.Sprintf("s-gone, message %d.", index+1), "target": target, "delivery": "steer"}))
		intents[index] = requireCommittedIntents(t, rig.database, message, 1)[0]
		ids[index] = intents[index].ID
	}
	release := listener.hold(t, intents[0].DedupeID)
	outbox, _ := rig.runRelay(t, nil)

	waitFor(t, "the first message's send held at the listener", func() bool {
		sends := listener.sendsUnder(intents[0].DedupeID)
		return len(sends) == 1 && sends[0].answered == sendHeld
	})
	waitFor(t, "the second message's attempt pinned to s-gone by its prepare while the first send is held", func() bool {
		return *messageAttempt(t, rig.database, intents[1].PostID, intents[1].Attempt).sessionID == session
	})
	// Both claims are aged past the renewal's age, as the claims of relays that waited that long
	// would be, each attempt's with its intent's, and the outbox's own renewal renews them.
	if _, err := rig.database.Pool.Exec(t.Context(), `
		with aged as (
			update delivery_intents set claimed_at = claimed_at - make_interval(secs => $2)
			where id = any($1::uuid[]) and state = 'pending'
			returning post_id, attempt, claimed_at
		)
		update message_deliveries d set claimed_at = aged.claimed_at
		from aged
		where d.message_id = aged.post_id and d.attempt = aged.attempt and d.state = 'pending'
	`, ids, (intentClaimRenewEvery + time.Second).Seconds()); err != nil {
		t.Fatalf("age the claims of both messages' intents: %v", err)
	}
	if err := outbox.renewPendingIntentClaims(t.Context(), outbox.instance); err != nil {
		t.Fatalf("renew the pending intents' claims: %v", err)
	}
	var renewed int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) from delivery_intents i
		join message_deliveries d on d.message_id = i.post_id and d.attempt = i.attempt
		where i.id = any($1::uuid[]) and i.state = 'pending'
		  and d.claimed_at = i.claimed_at and i.claimed_at > now() - make_interval(secs => $2)
	`, ids, intentClaimRenewEvery.Seconds()).Scan(&renewed); err != nil {
		t.Fatalf("read the renewed claims: %v", err)
	}
	if renewed != len(intents) {
		t.Fatalf("the renewal renewed %d of the %d pending intents' claims on both rows, want every one", renewed, len(intents))
	}
	if first := intentByID(t, rig.database, intents[0].ID); first.AttemptCount > 0 {
		t.Fatalf("the first send was held past the listener's call window (%s) and its intent backed off (%+v) before the renewal",
			dispatchenvoy.CallWindow, first)
	}

	release()
	if settled := awaitIntentSettled(t, rig.database, intents[0].ID); settled.State != model.IntentSent {
		t.Fatalf("message 1's intent settled as %+v, want sent to %s, r-gone's holder", settled, session)
	}
	if settled := awaitIntentSettled(t, rig.database, intents[1].ID); settled.State != model.IntentQueued {
		t.Fatalf("message 2's intent settled as %+v, want queued for %s by Dispatch: its claim, renewed while it waited "+
			"for its turn, is still its relay's", settled, session)
	}
	if published := queued.Published(); len(published) != 1 || published[0].Topic != contracts.LegacyAgentSubject(session) ||
		published[0].DedupeKey != contracts.AgentSendDedupeKey(session, intents[1].DedupeID) {
		t.Fatalf("Dispatch queued %+v, want message 2 once, on %s's subject under the key of the listener's send", published, session)
	}
	if got, want := sendsOnLane(listener.lanes.of(session)), []string{sendOf(intents[0].DedupeID)}; !slices.Equal(got, want) {
		t.Fatalf("%s's subject holds the sends %v, want %v: message 1's, once", session, got, want)
	}
}

// TestAnIntentOneRelayOfTheOutboxRunsIsNotRelayedBesideIt: an event's batch and the intent pass
// can reach one intent at once - the pass reads an intent past its bound whatever its event's
// state - and a second relay of it sends it again and can settle its attempt on that second
// send's answer: a queue publish the stream reports as a duplicate, with no envelope
// (TestATargetedMessageWhoseSendFindsNoLiveSessionIsQueuedByDispatch in internal/dispatch/api).
// While one relay of an intent runs, a second through the same outbox's Deps calls no relay,
// answers the intent unsettled with no retry, as a relay that finds the attempt's claim another
// sender's does, and stops the turns behind it. Once the first relay returns, the intent can be
// relayed again.
func TestAnIntentOneRelayOfTheOutboxRunsIsNotRelayedBesideIt(t *testing.T) {
	t.Parallel()
	var relays atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	deps := New(Deps{Intents: func(
		context.Context, model.DeliveryIntent, *model.SendTurn, model.Fence,
	) (model.IntentOutcome, error) {
		if relays.Add(1) == 1 {
			close(started)
			<-release
		}
		return model.IntentOutcome{Settled: true}, nil
	}}).deps
	intent := model.DeliveryIntent{ID: uuid.NewString()}
	first := make(chan model.IntentOutcome, 1)
	go func() {
		outcome, err := relayWithTurn(t.Context(), deps, uuid.Nil, intent, model.NewSendTurn(nil))
		if err != nil {
			t.Errorf("the first relay of the intent: %v", err)
		}
		first <- outcome
	}()
	<-started

	turn := model.NewSendTurn(nil)
	behind := model.NewSendTurn(turn)
	outcome, err := relayWithTurn(t.Context(), deps, uuid.Nil, intent, turn)
	if err != nil || outcome.Settled || outcome.Retry || relays.Load() != 1 {
		t.Fatalf("a second relay of an intent the first still relays answered %+v, %v after %d relays, "+
			"want it unsettled with no retry and no relay of its own", outcome, err, relays.Load())
	}
	if err := behind.Await(t.Context()); !errors.Is(err, model.ErrSendTurnStopped) {
		t.Fatalf("the turn behind the second relay's answered %v, want %v", err, model.ErrSendTurnStopped)
	}

	close(release)
	if outcome := <-first; !outcome.Settled {
		t.Fatalf("the first relay answered %+v, want the intent settled", outcome)
	}
	if outcome, err := relayWithTurn(t.Context(), deps, uuid.Nil, intent, model.NewSendTurn(nil)); err != nil ||
		!outcome.Settled || relays.Load() != 2 {
		t.Fatalf("a relay after the first returned answered %+v, %v after %d relays, want its own relay, settled",
			outcome, err, relays.Load())
	}
}

func TestALaneStartsNoRelayAfterOneThatStoppedAtItsTurn(t *testing.T) {
	t.Parallel()
	lane := intentLane{key: "session:s-ended"}
	for range chainRelayWindow + 2 {
		lane.intents = append(lane.intents, model.DeliveryIntent{ID: uuid.NewString()})
	}
	var relays atomic.Int32
	box := New(Deps{Intents: func(
		ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, _ model.Fence,
	) (model.IntentOutcome, error) {
		relays.Add(1)
		if intent.ID == lane.intents[0].ID {
			return model.IntentOutcome{}, model.ErrSendTurnStopped
		}
		return model.IntentOutcome{}, turn.Await(ctx)
	}})
	failed, fenced, settled := box.relayIntentLane(t.Context(), unfenced{}, box.deps, lane, true)
	if failed || fenced || settled {
		t.Errorf("the lane answered failed %v, fenced %v, settled %v, want none of them", failed, fenced, settled)
	}
	if got := relays.Load(); got != chainRelayWindow {
		t.Errorf("the lane started %d relays, want the %d already beside the one that stopped", got, chainRelayWindow)
	}
}

func TestAnIntentThatEndsWhileItWaitsHoldsBackNoLaterOne(t *testing.T) {
	t.Parallel()
	const session = "s-ended"
	for _, row := range []struct {
		name string
		post func(t *testing.T, rig *relayRig, body string) string
		pass func(box *Outbox) (failed bool)
	}{
		{
			name: "an event batch",
			post: func(t *testing.T, rig *relayRig, body string) string {
				return createdID(t, "the message "+body, dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/messages",
					map[string]any{"body": body, "target": "session:" + session, "delivery": "steer"}))
			},
			pass: func(box *Outbox) bool {
				end := box.scan(context.Background(), unfenced{})
				return end.failed || end.fenced || end.natsLost
			},
		},
		{
			name: "a lane of the intent pass",
			post: func(t *testing.T, rig *relayRig, body string) string {
				message := rig.directMessage(t, session, body)
				if _, err := rig.database.Pool.Exec(t.Context(), `update events set published_at = now() where id = $1`,
					eventOfPost(t, rig.database, "message.created", message)); err != nil {
					t.Fatalf("publish the event of the message %s: %v", body, err)
				}
				return message
			},
			pass: func(box *Outbox) bool {
				_, failed, fenced, _ := box.relayDueIntents(context.Background(), unfenced{}, false)
				return failed || fenced
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			intents := make([]model.DeliveryIntent, 3)
			for index := range intents {
				message := row.post(t, rig, fmt.Sprintf("s-ended, message %d.", index+1))
				intents[index] = requireCommittedIntents(t, rig.database, message, 1)[0]
			}
			ended := intents[1].PostID
			execute := func(statement string) {
				t.Helper()
				if _, err := rig.database.Pool.Exec(t.Context(), statement, ended); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			execute(`update message_deliveries set session_id = '' where message_id = $1`)
			deps, registry := countingRefusals(rig.deps(t))
			box := holding(t, deps)
			release := listener.hold(t, intents[0].DedupeID)
			passed := make(chan bool, 1)
			go func() { passed <- row.pass(box) }()
			testwait.UntilBeforeAnswer(t, "the second message to wait for its turn behind the first's held send", "the pass", passed, func() (string, bool) {
				pinned := *messageAttempt(t, rig.database, ended, 1).sessionID
				return pinned, pinned == session && len(listener.sendsUnder(intents[0].DedupeID)) == 1
			})
			execute(`update message_deliveries set claimed_at = now() - interval '1 hour', created_at = now() - interval '1 hour' where message_id = $1`)
			if attempt := createdAttempt(t, "send the second message as btw instead",
				dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/messages/"+ended+"/deliveries", map[string]any{"delivery": "btw"})); attempt != 2 {
				t.Fatalf("the Retry opened attempt %d, want 2", attempt)
			}

			release()
			if failed := testwait.Receive(t, "the pass", passed); failed {
				t.Error("the pass failed, want it to go on past the message that had ended")
			}
			if reasons := failureReasons(t, registry); strings.Contains(reasons, "publish_failures_total{") {
				t.Errorf("the pass counted a publish failure:\n%s", reasons)
			}
			if got, want := sendsOnLane(listener.lanes.of(session)), []string{sendOf(intents[0].DedupeID), sendOf(intents[2].DedupeID)}; !slices.Equal(got, want) {
				t.Errorf("after the one pass %s's subject holds the sends %v, want the first and the third message's: %v", session, got, want)
			}
			for index, want := range []string{model.IntentSent, model.IntentFailed, model.IntentSent} {
				if got := intentByID(t, rig.database, intents[index].ID); got.State != want || got.AttemptCount != 0 || got.NextAttemptAt != nil {
					t.Errorf("message %d's intent reads %+v after the one pass, want it %s with nothing backed off", index+1, got, want)
				}
			}
			var backedOff int
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select count(*) from events where published_at is null and next_attempt_at is not null
			`).Scan(&backedOff); err != nil {
				t.Fatalf("count the events backed off: %v", err)
			}
			if backedOff != 0 {
				t.Errorf("the pass backed off %d events, want none", backedOff)
			}
		})
	}
}

// A lost publisher hold stops the batch without counting the intent or a publish failure.
func TestAnIntentFencedByThePublisherHoldStopsItsChainWithoutCounting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		hold      fence
		wantCalls int32
	}{
		{"deadline passed", resumedPastTheDeadline{}, 0},
		{"hold lost during relay", unfenced{}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var calls atomic.Int32
			deps, registry := countingRefusals(Deps{Intents: func(
				ctx context.Context, _ model.DeliveryIntent, turn *model.SendTurn, _ model.Fence,
			) (model.IntentOutcome, error) {
				if err := turn.Await(ctx); err != nil {
					return model.IntentOutcome{}, err
				}
				calls.Add(1)
				return model.IntentOutcome{}, errIntentFenced
			}})
			first := &chainSend{dest: destination{intent: &model.DeliveryIntent{ID: "first"}}}
			second := &chainSend{dest: destination{intent: &model.DeliveryIntent{ID: "second"}}}
			sendChains(t.Context(), deps, row.hold, uuid.Nil, nil,
				[]*chain{{owner: "owner", sends: []*chainSend{first, second}}}, func(string) {})
			if calls.Load() != row.wantCalls {
				t.Fatalf("relay calls = %d, want %d", calls.Load(), row.wantCalls)
			}
			if !first.fenced || first.state != lost || first.sent() || second.sent() {
				t.Fatalf("first send = %+v, second = %+v; want the first fenced and neither counted", first, second)
			}
			response := httptest.NewRecorder()
			registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if strings.Contains(response.Body.String(), `reason="failed"`) {
				t.Fatalf("a fenced intent counted a publish failure: %s", response.Body.String())
			}
		})
	}
}

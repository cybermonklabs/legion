//go:build testhooks

package outbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
<<<<<<< HEAD
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
=======
	"github.com/sjawhar/envoy/internal/testwait"
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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
			testwait.Span(t, 300*time.Millisecond, "a claimed intent that sends before its turn shows it at the listener alone, and one that waits for its turn shows nothing")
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
// taking back the session and the resolution error their relay recorded, so the next try of each
// reaches whom it would have reached had it never started: a role's holder at delivery, not the
// holder when it stopped (R2, D1). Three posts to s-stop, whose sends the stand-in answers 503 (a
// transport failure the relay retries), are written before the outbox runs, which rests on a
// timer clock nothing moves but the test: three comments mentioning s-stop, or three issue
// messages to r-stop, a role s-stop holds, which the issue message route stores as comments
// mentioning the role. Each post's intent is a destination of its event on the issue's chain to
// s-stop, so the batch relays the second and the third beside the first. The first post's send is
// taken and its intent backed off; the listener takes no send under the second or the third post's
// key, both intents are pending with no try counted, and neither attempt names a session or a
// resolve error. Once the stand-in takes sends and the intents are due, s-stop's subject holds the
// three in order, each once.
func TestASendThatWillBeRetriedStopsTheSendsBehindIt(t *testing.T) {
	t.Parallel()
	const session, role = "s-stop", "r-stop"
	for _, row := range []struct {
		name string
		// post writes the number'th post to s-stop through rig's API server and answers its id.
		post func(t *testing.T, rig *relayRig, number int) string
	}{
		{
			name: "comments mentioning the session",
			post: func(t *testing.T, rig *relayRig, number int) string {
				return rig.mention(t, fmt.Sprintf("s-stop, mention %d.", number), nil, "session:"+session)
			},
		},
		{
			name: "issue messages to a role the session holds",
			post: func(t *testing.T, rig *relayRig, number int) string {
				return createdID(t, fmt.Sprintf("the message %d to role:%s", number, role),
					dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/messages",
						map[string]any{"body": fmt.Sprintf("r-stop, message %d.", number), "target": "role:" + role, "delivery": "steer"}))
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
				var recorded string
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select concat_ws(', ', 'session ' || session_id, 'resolve error ' || resolve_error)
					from comment_deliveries
					where comment_id = $1 and target = $2 and attempt = $3
				`, intent.PostID, intent.Target, intent.Attempt).Scan(&recorded); err != nil {
					t.Fatalf("read attempt %d of %s's mention of %s: %v", intent.Attempt, intent.PostID, intent.Target, err)
				}
				if recorded != "" {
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

// TestATakeThatLandsWhileARelayWaitsForItsTurnOutlivesTheStop: a session's take of a post as its
// turn names it on the post's attempt and leaves the attempt pending (takeCommentDeliveryOf), so it
// can land while the post's relay has named that same session on the attempt (its prepare) and
// waits for its turn behind a send the relay will try again. The turn then stops that relay, whose
// undo puts back what its prepare wrote (undoStoppedMentionResolution); the attempt still names the
// session that took it and is still taken. Two posts to s-take, whose sends the stand-in answers 503
// (a transport failure the relay retries), are written before the outbox runs, which rests on a
// timer clock nothing moves but the test: two moved messages, written as the base writes one and
// relayed by release 1 since no base process is live, or two direct posts written at release 1's
// route. The stand-in holds the first post's send. Once the second post's relay has named s-take on
// its attempt, s-take takes the second post, inside the listener's call window
// (dispatchenvoy.CallWindow), past which the first send would end by itself: right after the take
// the first intent has no try counted, so its send is still held and no stop came before the take.
// Released, the first send is answered 503 and its intent backed off, and the second post's relay
// is stopped by its turn, its intent pending with no try counted and no send under its key. A row
// whose reads before the attempt's last read do not hold has not reached the race, and fails so.
func TestATakeThatLandsWhileARelayWaitsForItsTurnOutlivesTheStop(t *testing.T) {
	t.Parallel()
	const session = "s-take"
	const target = "session:" + session
	for _, row := range []struct {
		name string
		post func(t *testing.T, rig *relayRig, number int) string
	}{
		{
			name: "moved messages",
			post: func(t *testing.T, rig *relayRig, number int) string {
				return rig.baseDirectMessage(t, session, fmt.Sprintf("s-take, moved message %d.", number))
			},
		},
		{
			name: "direct posts",
			post: func(t *testing.T, rig *relayRig, number int) string {
				return rig.directPost(t, session, fmt.Sprintf("s-take, direct post %d.", number))
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
			rig := newRelayRig(t, listener)
			first := requireCommittedIntents(t, rig.database, row.post(t, rig, 1), 1)[0]
			second := requireCommittedIntents(t, rig.database, row.post(t, rig, 2), 1)[0]
			if pinned := commentAttempt(t, rig.database, second.PostID, target, second.Attempt).sessionID; pinned != nil {
				t.Fatalf("the second post's attempt names %s before any relay runs, want no session: "+
					"the row waits for its relay's prepare to name one", *pinned)
			}
			deps := rig.deps(t)
			relay := deps.Intents
			secondReturned := make(chan error, 1)
			deps.Intents = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
				outcome, err := relay(ctx, intent, turn, fence)
				if intent.ID == second.ID {
					select {
					case secondReturned <- err:
					default:
					}
				}
				return outcome, err
			}
			release := listener.hold(t, first.DedupeID)
			_, atRest := rig.runRelayOn(t, deps, clocktest.New(time.Time{}))

			waitFor(t, "the first post's send held at the listener", func() bool {
				sends := listener.sendsUnder(first.DedupeID)
				return len(sends) == 1 && sends[0].answered == sendHeld
			})
			waitFor(t, "the second post's attempt named "+session+" by its relay's prepare while the first send is held", func() bool {
				pinned := commentAttempt(t, rig.database, second.PostID, target, second.Attempt).sessionID
				return pinned != nil && *pinned == session
			})
			if taken := takeAs(t, rig.handler, second.PostID, second.Attempt, session); taken.Code != http.StatusOK {
				t.Fatalf("%s's take of the second post: status=%d body=%s, want 200", session, taken.Code, taken.Body.String())
			}
			if held := intentByID(t, rig.database, first.ID); held.AttemptCount != 0 {
				t.Fatalf("the first post's intent reads %+v right after the take, want no try counted: its send was held past "+
					"the listener's call window (%s), so the take did not land while the second relay waited for its turn",
					held, dispatchenvoy.CallWindow)
			}

			release()
			awaitFailedTry(t, rig.database, first.ID, 1)
			if err := testwait.Receive(t, "the second post's relay to return", secondReturned); !errors.Is(err, model.ErrSendTurnStopped) {
				t.Fatalf("the second post's relay answered %v, want %v: it did not wait for its turn behind the first send",
					err, model.ErrSendTurnStopped)
			}
			atRest("the holder resting with the first post backed off")
			if held := intentByID(t, rig.database, second.ID); held.State != model.IntentPending || held.AttemptCount != 0 {
				t.Fatalf("the second post's intent reads %+v once its turn stopped it, want it pending with no try counted", held)
			}
			if sends := listener.sendsUnder(second.DedupeID); len(sends) > 0 {
				t.Fatalf("the listener took %v under the second post's key, want none: its turn stopped its relay", sends)
			}

			var pinned, acceptedAs string
			var accepted bool
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select coalesce(session_id, ''), accepted_at is not null, coalesce(accepted_as, '') from comment_deliveries
				where comment_id = $1 and target = $2 and attempt = $3
			`, second.PostID, target, second.Attempt).Scan(&pinned, &accepted, &acceptedAs); err != nil {
				t.Fatalf("read the second post's attempt: %v", err)
			}
			if pinned != session || !accepted || acceptedAs != "user_turn" {
				t.Fatalf("the second post's attempt names session %q, accepted %t as %q, once its stopped relay's undo ran; "+
					"want %s, accepted as user_turn: the undo took back the session the take named", pinned, accepted, acceptedAs, session)
			}
		})
	}
}

// TestAClaimRenewedWhileARelayWaitsForItsTurnLeavesItTheRelays: the outbox renews the claim of
// every pending intent older than intentClaimRenewEvery, on its attempt and on the intent alike
// (renewPendingIntentClaims), and a relay's wait for its turn and its send can together last
// longer than that. An issue message to a session the listener has no record of, past the
// listener's take-over window, is queued by the relay itself once it has taken its claim again
// (renewCommentIntentClaim, QueueForUnknownSession): the issue message route stores it as a
// comment whose one mention queues for an unknown session. That write takes the attempt while it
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
	queued := conversations.NewAgentPublishRecorder()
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
		pinned := commentAttempt(t, rig.database, intents[1].PostID, intents[1].Target, intents[1].Attempt).sessionID
		return pinned != nil && *pinned == session
	})
	// Both claims are aged past the renewal's age, as the claims of relays that waited that long
	// would be, each attempt's with its intent's, and the outbox's own renewal renews them.
	if _, err := rig.database.Pool.Exec(t.Context(), `
		with aged as (
			update delivery_intents set claimed_at = claimed_at - make_interval(secs => $2)
			where id = any($1::uuid[]) and state = 'pending'
			returning post_id, target, attempt, claimed_at
		)
		update comment_deliveries d set claimed_at = aged.claimed_at
		from aged
		where d.comment_id = aged.post_id and d.target = aged.target and d.attempt = aged.attempt and d.state = 'pending'
	`, ids, (intentClaimRenewEvery + time.Second).Seconds()); err != nil {
		t.Fatalf("age the claims of both messages' intents: %v", err)
	}
	if err := outbox.renewPendingIntentClaims(t.Context(), outbox.instance); err != nil {
		t.Fatalf("renew the pending intents' claims: %v", err)
	}
	var renewed int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) from delivery_intents i
		join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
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

func TestDefiniteNoSendKeepsFirstTryEligibilityAcrossClaimRenewal(t *testing.T) {
	t.Parallel()
	const session, role = "s-no-send", "r-no-send"
	for _, change := range []string{"unchanged_claim", "renewed_claim", "replacement_holder", "canceled_relay", "unreadable_hold"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			relayCtx, cancelRelay := context.WithCancel(ctx)
			defer cancelRelay()
			var rig *relayRig
			var box *Outbox
			var intent model.DeliveryIntent
			var firstTry time.Time
			var requests []rolesend.Request
			readClaim := func() time.Time {
				t.Helper()
				var intentClaim, attemptClaim time.Time
				if err := rig.database.Pool.QueryRow(ctx, `
					select i.claimed_at, d.claimed_at
					from delivery_intents i join message_deliveries d on d.message_id = i.post_id and d.attempt = i.attempt
					where i.id = $1 and i.state = 'pending' and d.state = 'pending'
				`, intent.ID).Scan(&intentClaim, &attemptClaim); err != nil {
					t.Fatalf("read the intent and attempt claims: %v", err)
				}
				if !intentClaim.Equal(attemptClaim) {
					t.Fatalf("the intent claim %v differs from the attempt claim %v", intentClaim, attemptClaim)
				}
				return intentClaim
			}
			sender := sendsRoles(func(request rolesend.Request) rolesend.Answer {
				t.Helper()
				requests = append(requests, request)
				if request.Role != role || request.PublicationID != "publish."+intent.DedupeID ||
					request.Envelope.ControllerDelivery != contracts.ControllerDeliveryDeliberate {
					t.Fatalf("the role sender got %+v, want the deliberate message for %s under its original key", request, role)
				}
				if len(requests) > 1 {
					return rolesend.Answer{Outcome: rolesend.Delivered, Holder: session, EventID: uuid.NewString()}
				}
				stamped := intentByID(t, rig.database, intent.ID)
				if stamped.FirstTriedAt == nil || stamped.AttemptCount != 0 || holdingProcess(t, rig.database) != box.instance {
					t.Fatalf("the sender entered with intent %+v, want a first-try stamp before the send and the original publisher hold", stamped)
				}
				firstTry = *stamped.FirstTriedAt
				before := readClaim()
				switch change {
				case "renewed_claim":
					if _, err := rig.database.Pool.Exec(ctx, `
						with aged as (
							update delivery_intents
							set claimed_at = claimed_at - make_interval(secs => $2)
							where id = $1 returning post_id, attempt, claimed_at
						)
						update message_deliveries d set claimed_at = aged.claimed_at
						from aged where d.message_id = aged.post_id and d.attempt = aged.attempt
					`, intent.ID, (intentClaimRenewEvery + time.Second).Seconds()); err != nil {
						t.Fatalf("make the original holder's claims due for renewal: %v", err)
					}
					if err := box.renewPendingIntentClaims(ctx, box.instance); err != nil {
						t.Fatalf("renew the pending claims: %v", err)
					}
					if renewed := readClaim(); !renewed.After(before) || holdingProcess(t, rig.database) != box.instance {
						t.Fatalf("the original holder's mirrored claims went from %v to %v, want both renewed under that holder", before, renewed)
					}
				case "replacement_holder":
					replacement := uuid.New()
					holdRow(t, rig.database, replacement)
					if held := readClaim(); !held.Equal(before) || holdingProcess(t, rig.database) != replacement {
						t.Fatalf("the replacement holder left the claims at %v, want the unchanged timestamp %v", held, before)
					}
					cancelRelay()
				case "unreadable_hold":
					if _, err := rig.database.Pool.Exec(ctx, `alter table duty_holds rename to unreadable_duty_holds`); err != nil {
						t.Fatalf("make the durable publisher hold unreadable in the test database: %v", err)
					}
					var live bool
					err := rig.database.Pool.QueryRow(ctx, `select expires_at > now() from duty_holds where name = $1`,
						publisherHold).Scan(&live)
					if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42P01" {
						t.Fatalf("UNKNOWN: reading the publisher hold returned %v, want undefined table", err)
					}
					cancelRelay()
				case "canceled_relay":
					var live bool
					if err := rig.database.Pool.QueryRow(ctx, `
						select holder = $2 and expires_at > now()
						from duty_holds where name = $1
					`, publisherHold, box.instance).Scan(&live); err != nil || !live {
						t.Fatalf("UNKNOWN: before cancellation, the original durable publisher hold is live=%t, %v", live, err)
					}
					cancelRelay()
				}
				return rolesend.Answer{Outcome: rolesend.NotSent}
			})
			listener := newStandInListener(t, map[string]string{session: answersStored}, map[string]string{role: session})
			rig = newRelayRig(t, listener, func(input *api.DepsInput) { input.RoleSender = sender })
			box = holding(t, rig.deps(t))
			post := createdID(t, "the deliberate message to the role",
				dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/messages",
					map[string]any{"body": "Please read this message.", "target": "role:" + role, "delivery": "steer"}))
			committed := requireCommittedIntents(t, rig.database, post, 1)[0]
			selectIntent := func() model.DeliveryIntent {
				t.Helper()
				selected, err := box.loadDuePassIntents(ctx, true, nil)
				if err != nil || len(selected) != 1 || selected[0].ID != committed.ID {
					t.Fatalf("the intent pass selected %+v, %v, want the intent for %s", selected, err, post)
				}
				return selected[0]
			}
			intent = selectIntent()
			if intent.GivesUp() || intent.FirstTriedAt != nil {
				t.Fatalf("the native first attempt was selected as %+v, want it untried and eligible", intent)
			}
			outcome, err := relayWithTurn(relayCtx, box.deps, box.instance, intent, nil)
			pending := intentByID(t, rig.database, intent.ID)
			if change == "unreadable_hold" {
				if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42P01" {
					t.Errorf("cleanup of the unreadable hold returned %v, want the database read failure", err)
				}
			} else if !errors.Is(err, errIntentFenced) && !(change == "canceled_relay" && errors.Is(err, context.Canceled)) {
				t.Errorf("the definite no-send returned %v, want the relay fenced", err)
			}
			if outcome.Settled || len(requests) != 1 ||
				pending.State != model.IntentPending || pending.AttemptCount != 0 || pending.LastError != nil {
				t.Fatalf("the definite no-send returned %+v, %v after %d requests and left %+v, want a fenced pending attempt", outcome, err, len(requests), pending)
			}
			if change == "replacement_holder" || change == "unreadable_hold" {
				if pending.FirstTriedAt == nil || !pending.FirstTriedAt.Equal(firstTry) {
					t.Fatalf("the unauthorized cleanup left a first-try stamp of %v, want %v preserved", pending.FirstTriedAt, firstTry)
				}
				return
			}
			if pending.FirstTriedAt != nil {
				t.Errorf("the definite no-send left a first-try stamp of %v under the same publisher hold", pending.FirstTriedAt)
			}
			ageIntent(t, rig.database, intent.ID, model.IntentMaxRetryAge)
			aged := selectIntent()
			outcome, err = relayWithTurn(ctx, box.deps, box.instance, aged, nil)
			sent := intentByID(t, rig.database, intent.ID)
			attempt := messageAttempt(t, rig.database, post, intent.Attempt)
			if aged.GivesUp() || err != nil || !outcome.Settled || len(requests) != 2 || sent.State != model.IntentSent ||
				sent.FirstTriedAt == nil || !sent.FirstTriedAt.After(firstTry) || attempt.state != model.DeliveryStateSent ||
				attempt.sessionID == nil || *attempt.sessionID != session {
				t.Fatalf("the aged intent selected as %+v, returned %+v, %v after %d requests, and left intent %+v and attempt %+v; want one acknowledged send",
					aged, outcome, err, len(requests), sent, attempt)
			}
		})
	}
}

// TestAnIntentOneRelayOfTheOutboxRunsIsNotRelayedBesideIt: an event's batch and the intent pass
// can reach one intent at once - the pass reads an intent past its bound whatever its event's
// state - and a second relay of it sends it again and can settle its attempt on that second
// send's answer: a queue publish the stream reports as a duplicate, with no envelope
// (TestATargetedMessageWhoseSendFindsNoLiveSessionIsQueuedByDispatch in internal/dispatch/api).
// While one relay of an intent runs, a second through the same outbox's Deps calls no relay,
// answers the intent unsettled with no retry and says it made no send (model.IntentOutcome's
// Unsent), as a relay that finds the attempt's claim another sender's does, and stops the turns
// behind it. Once the first relay returns, the intent can be relayed again.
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
	if err != nil || outcome.Settled || outcome.Retry || !outcome.Unsent || relays.Load() != 1 {
		t.Fatalf("a second relay of an intent the first still relays answered %+v, %v after %d relays, "+
			"want it unsettled with no retry, no send and no relay of its own", outcome, err, relays.Load())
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

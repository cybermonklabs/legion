package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

// TestASessionWhoseMentionFailsGetsItsOtherCopyAfterTheIntent: a session whose mention's intent
// ends failed still gets the comment, by the copy the comment's event owes it anyway, and a
// session whose mention was sent gets the mention alone (dispatch://INFRA-7343, D4; plan v9, W1
// and W4's mention rule for an event that has intents). s-d4 is owed a copy of the comment five
// ways, a row each - the five D4 names: as the follower of the ask the comment answers (it opened
// the ask), as the session that holds the issue, as the session the issue is routed to, as a
// session the thread's document credits on an issue another session claims, and as a session that
// wrote in the thread and left it. The comment mentions s-d4. Where the
// stand-in refuses the mention as the listener refuses a mode the session does not advertise
// (403), the copy reaches s-d4's subject once, after the intent settled failed - the intent's
// state as the copy was published is written beside it (lanePublisher.note) - under the failed
// mention's key, contracts.AgentSendDedupeKey(s-d4, the mention's idempotency key), so a host that
// holds the mention drops it; and no comment_fallback_copies row is written for the comment, whose
// copy waits on the intent's chain instead. Where the stand-in takes the mention, s-d4's subject
// holds the mention once and no copy of the comment's event.
//
// The last two rows are the ones the rules that leave a session out decide: the credits filter
// drops a session a document credits alone on an issue a session claims, and the thread's leave
// drops a session that left it (addAuthorRoutes.considerCredit, threadLeave.keeps). Each keeps
// such a session where a mention of the comment decides its copy, which for an event that has
// delivery intents is what that event's session: intent targets say
// (destinations.mentionDecidesCopy). A rule that dropped the session before that was asked would
// leave the comment its mention failed to reach it with no road at all.
//
// Each row reads what the event recorded beside what the session's subject holds: the copy the
// mention's intent delivered is skipped, and a skipped copy is sent to nobody, so the event's
// published_destinations must not name the session's own subject. That record is what says the
// session was sent the comment, so recording a skipped copy would count the same delivery twice.
// Session answers instead list committed recipients and intents, once per comment.
//
// An event with a mark that this build does not decode, for its payload or for its type, follows the
// same rule: its mentions are read from its intents.
func TestASessionWhoseMentionFailsGetsItsOtherCopyAfterTheIntent(t *testing.T) {
	t.Parallel()
	const session = "s-d4"
	const documentClaimant = "s-d4-claimant"
	mentioned := model.Actor{Kind: "session", ID: session}
	alice := model.Actor{Kind: "user", ID: "alice"}
	// Each seed prepares the issue for one way the comment is owed to s-d4 and answers the
	// comment input beside its body and its mention of s-d4.
	follower := func(t *testing.T, rig *relayRig) map[string]any {
		return map[string]any{
			"ask_id": seedAsk(t, rig.database, relayIssue, mentioned, "Which order does the publisher keep?"),
		}
	}
	claimant := func(t *testing.T, rig *relayRig) map[string]any {
		claimIssue(t, rig.database, relayIssue, mentioned)
		return nil
	}
	route := func(t *testing.T, rig *relayRig) map[string]any {
		if _, err := rig.database.Pool.Exec(context.Background(),
			`update issues set route = $2 where key = $1`, relayIssue, "session:"+session); err != nil {
			t.Fatalf("route the issue to %s: %v", session, err)
		}
		return nil
	}
	// documentCredit: a person's comment anchored on a document s-d4 wrote, on an issue another
	// session claims. s-d4 is credited with that document and named by nothing else of the
	// comment, so the credits filter is what decides its copy (addAuthorRoutes.considerCredit,
	// documentCreditsSQL). The document is uploaded through the API, so its live tree is one the
	// anchor's quote resolves in.
	documentCredit := func(t *testing.T, rig *relayRig) map[string]any {
		claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: documentClaimant})
		uploaded := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/artifacts",
			map[string]any{"name": "notes.md", "content": "# Notes\n\nThe order the publisher keeps.\n"})
		if uploaded.Code != http.StatusCreated {
			t.Fatalf("upload the issue's document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
		}
		var answer struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		if err := json.Unmarshal(uploaded.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the upload's answer %s: %v", uploaded.Body.String(), err)
		}
		// The document is the mentioned session's work, as its own upload would leave it: the
		// credit the filter drops on an issue another session claims.
		credit, err := json.Marshal(mentioned)
		if err != nil {
			t.Fatalf("encode the document's creator: %v", err)
		}
		if _, err := rig.database.Pool.Exec(context.Background(),
			`update artifacts set created_by = $2 where id = $1`, answer.Artifact.ID, credit); err != nil {
			t.Fatalf("credit %s with the issue's document: %v", session, err)
		}
		return map[string]any{"anchor": map[string]any{"artifact": answer.Artifact.ID, "quote": "order"}}
	}
	// threadLeaver: a person's reply in a thread s-d4 wrote in and then left, which is what the
	// thread's leave drops (loadThreadLeaves: a leave stands while the session wrote nothing in
	// the thread after it, so the row is written after that comment).
	threadLeaver := func(t *testing.T, rig *relayRig) map[string]any {
		root := seedThreadComment(t, rig.database, relayIssue, "", alice, nil)
		seedThreadComment(t, rig.database, relayIssue, "", mentioned, &root)
		if _, err := rig.database.Pool.Exec(context.Background(), `
			insert into comment_thread_follows (comment_id, session_id, follows) values ($1, $2, false)
		`, root, session); err != nil {
			t.Fatalf("leave the thread of %s: %v", root, err)
		}
		return map[string]any{"reply_to": root}
	}
	for _, row := range []struct {
		name        string
		seed        func(t *testing.T, rig *relayRig) map[string]any
		refused     bool
		otherCopyTo string
	}{
		{name: "a follower whose mention fails", seed: follower, refused: true},
		{name: "a follower whose mention is sent", seed: follower},
		{name: "the claimant whose mention fails", seed: claimant, refused: true},
		{name: "the claimant whose mention is sent", seed: claimant},
		{name: "the route whose mention fails", seed: route, refused: true},
		{name: "the route whose mention is sent", seed: route},
		{name: "a document credit whose mention fails", seed: documentCredit, refused: true, otherCopyTo: documentClaimant},
		{name: "a document credit whose mention is sent", seed: documentCredit, otherCopyTo: documentClaimant},
		{name: "a thread leaver whose mention fails", seed: threadLeaver, refused: true},
		{name: "a thread leaver whose mention is sent", seed: threadLeaver},
	} {
		for reading, stored := range map[string]struct {
			marked bool
			later  string
		}{
			"with a mark":  {marked: true},
			"with no mark": {},
			"with a mark and a payload that does not decode": {marked: true, later: `payload = payload || '{"body":7}'`},
			"with a mark and a type that is not declared":    {marked: true, later: `type = 'future.event'`},
		} {
			t.Run(row.name+", "+reading, func(t *testing.T) {
				t.Parallel()
				answer := answersStored
				if row.refused {
					answer = answersModeRefused
				}
				listener := newStandInListener(t, map[string]string{session: answer}, nil)
				rig := newRelayRig(t, listener)
				if stored.marked {
					rig.broker.RecordRecipients()
				}
				comment := rig.mention(t, "s-d4, keep the current order.", row.seed(t, rig), "session:"+session)
				intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
				created := eventOfPost(t, rig.database, "comment.created", comment)
				var hasMark bool
				if err := rig.database.Pool.QueryRow(context.Background(),
					`select exists (select from event_recipients_written where event_id = $1)`, created).Scan(&hasMark); err != nil {
					t.Fatalf("read the mark of event %d: %v", created, err)
				}
				if hasMark != stored.marked {
					t.Fatalf("event %d has a mark=%t before the relay runs, want %t", created, hasMark, stored.marked)
				}
				if stored.later != "" {
					if _, err := rig.database.Pool.Exec(context.Background(), `update events set `+stored.later+` where id = $1`, created); err != nil {
						t.Fatalf("make event %d one that a later build wrote: %v", created, err)
					}
				}
				rig.published.setNote(func(to string, item contracts.Envelope) string {
					if to != session || item.EventID != envelopeKey(created) {
						return ""
					}
					intents, err := readDeliveryIntents(context.Background(), rig.database, `post_id = $1`, comment)
					if err != nil {
						return "unread: " + err.Error()
					}
					var states []string
					for _, intent := range intents {
						states = append(states, intent.State)
					}
					return strings.Join(states, ",")
				})

				deps := rig.deps(t)
				var broker *envoybustest.Client
				if row.otherCopyTo != "" {
					broker = startMentionCopyBroker(t)
					authority := roleRig{client: broker, conn: broker.Connection(), database: rig.database}
					authority.serveDeliveryAuthority(t, nil)
					type automaticCopies interface {
						PublishAutomaticEnvelope(context.Context, string, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error)
					}
					deps.Publisher = struct {
						*lanePublisher
						automaticCopies
					}{rig.published, broker}
					deps.ControllerDeliveryGate = true
				}
				rig.runRelayOn(t, deps, nil)
				settled := awaitIntentSettled(t, rig.database, intent.ID)
				waitFor(t, fmt.Sprintf("the comment's event %d published", created), func() bool {
					return publishedAt(t, rig.database, created) != nil
				})
				if broker != nil {
					subject := contracts.LegacyAgentSubject(row.otherCopyTo)
					copy, err := broker.JS().GetLastMsg(testnatsstream.NotificationsStream, subject)
					if err != nil {
						t.Fatalf("read the admitted claimant copy on %s: %v", subject, err)
					}
					if got := envelopeEventID(t, copy.Data); got != created {
						t.Fatalf("the claimant received event %d, want the new comment's event %d", got, created)
					}
				}

				key := model.CommentMentionIdempotencyKey(comment, "session:"+session, "steer", 1)
				lane := listener.lanes.of(session)
				// subject is where every copy of the comment bound for the session lands, the mention's
				// own among them; recorded is what the event's own publish says it reached
				// (its published_destinations), which names no subject the batch sent nothing to.
				subject := contracts.LegacyAgentSubject(session)
				recorded, _ := publishedDestinations(t, rig.database, created)
				if !row.refused {
					if settled.State != model.IntentSent {
						t.Fatalf("the mention's intent settled as %+v, want sent", settled)
					}
					if countOfCopies(lane, sendOf(key)) != 1 || countOfCopies(lane, envelopeKey(created)) != 0 {
						t.Fatalf("%s's subject holds %+v, want the mention once and no copy of the comment's event %d beside it", session, lane, created)
					}
					if slices.Contains(recorded, subject) {
						t.Fatalf("the comment's event %d recorded %v, want no copy of it to %s: the copy the mention's "+
							"intent delivered is skipped, and a skipped copy is sent to nobody, so the event's record "+
							"must not say the session was sent the comment", created, recorded, subject)
					}
					return
				}
				if settled.State != model.IntentFailed {
					t.Fatalf("the mention's intent settled as %+v, want failed on the stand-in's refusal", settled)
				}
				if copies := countOfCopies(lane, envelopeKey(created)); copies != 1 {
					t.Fatalf("%s's subject holds %d copies of the comment's event %d (%+v), want one: the copy it is owed, once its mention failed",
						session, copies, created, lane)
				}
				taken := lane[indexOf(lane, envelopeKey(created))]
				if want := contracts.AgentSendDedupeKey(session, key); taken.key != want {
					t.Fatalf("the copy of the comment reached %s under %q, want the failed mention's key %q", session, taken.key, want)
				}
				if taken.note != model.IntentFailed {
					t.Fatalf("the copy of the comment reached %s while the mention's intent read %q, want it after the intent settled %s",
						session, taken.note, model.IntentFailed)
				}
				if !slices.Contains(recorded, subject) {
					t.Fatalf("the comment's event %d recorded %v, want the copy to %s it published once the mention failed",
						created, recorded, subject)
				}
				var held int
				if err := rig.database.Pool.QueryRow(context.Background(),
					`select count(*) from comment_fallback_copies where comment_id = $1`, comment).Scan(&held); err != nil {
					t.Fatalf("count the comment's fallback copies: %v", err)
				}
				if held != 0 {
					t.Fatalf("the outbox wrote %d comment_fallback_copies rows for a comment whose mention has an intent, want none", held)
				}
			})
		}
	}
}

// A copy of a comment whose mention's intent is still pending waits for that mention's outcome,
// and that wait is a hold and not a failure: the event settles blocked (settleEvent, sendState
// waiting), so no attempt is counted toward the dead-letter threshold the scan logs at
// (retry.DeadLetterAttempts, backOffAttempt), no publish failure is counted on the metric an
// operator alerts on, and no ERROR line is written for a copy nothing of the bus ever refused
// (dispatch://INFRA-7343, D4).
//
// The wait is reached through a Retry: it opens attempt 2, so attempt 1's intent waits under D2's
// newest rule and attempt 2's is the intent pass's, and the comment's event carries no intent
// destination at all (eventDestinations takes a pending attempt-1 intent alone). Its claimant
// copy - the session's own, which the mention is on its way to - is then decided on its chain
// with the mention pending, which is decidePostIntentCopy's wait arm (errIntentCopyWaits). The
// listener is down, so both attempts stay pending until the test lets the mention through, and
// the event is blocked for as long as that lasts; once the mention is sent the copy behind it is
// skipped and the event publishes, its whole wait having counted no attempt.
//
// Not parallel: it swaps the default logger (logtest.SetDefault).
func TestACopyWaitingForItsMentionsIntentBlocksItsEventAndCountsNoFailure(t *testing.T) {
	const session = "s-d4-wait"
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
	rig := newRelayRig(t, listener)
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: session})
	target := "session:" + session
	comment := rig.mention(t, "s-d4-wait, the listener is down.", nil, target)
	requireCommittedIntents(t, rig.database, comment, 1)
	retried := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		map[string]any{"delivery": "steer", "target": target})
	if attempt := createdAttempt(t, "the mention's Retry", retried); attempt != 2 {
		t.Fatalf("the Retry opened attempt %d, want 2 beside attempt 1, which is pending", attempt)
	}
	intents := intentsOfPost(t, rig.database, comment)
	if len(intents) != 2 {
		t.Fatalf("the comment holds the intents %+v, want attempt 2's beside attempt 1's", intents)
	}
	created := eventOfPost(t, rig.database, "comment.created", comment)

	timers := clocktest.New(time.Time{})
	deps, registry := countingRefusals(rig.deps(t))
	before := databaseNow(t, rig.database)
	rig.runRelayOn(t, deps, timers)
	var due *time.Time
	waitFor(t, fmt.Sprintf("the comment's event %d settled with its copy waiting for the mention", created), func() bool {
		_, due = nextAttempt(t, rig.database, created)
		return due != nil
	})
	after := databaseNow(t, rig.database)

	if attempts, _ := nextAttempt(t, rig.database, created); attempts != 0 {
		t.Fatalf("the comment's event counted %d publish attempt(s) while its copy waited for the mention's intent, "+
			"want none: the wait is a hold and nothing failed, and an attempt counted here runs the event up to the "+
			"dead-letter threshold on a mention that is simply still being sent", attempts)
	}
	if !waitsFromScan(due, before, after) {
		t.Fatalf("the event's next attempt is %v, want mentionPendingDelay after the scan between %v and %v, as a copy "+
			"held for a mention's send waits", due, before, after)
	}
	if at := publishedAt(t, rig.database, created); at != nil {
		t.Fatalf("the comment's event was published at %v while its mention's intent was pending, want it held until "+
			"the copy behind that intent can be decided", at)
	}
	if reasons := failureReasons(t, registry); strings.Contains(reasons, "publish_failures_total{") {
		t.Fatalf("the outbox counted publish failures while the copy waited:\n%s\nwant none: the copy was sent to "+
			"nobody, so nothing of the bus failed", reasons)
	}
	if lines := loggedLines(&logged, "ERROR", "dispatch outbox: publish event", fmt.Sprintf("event_id=%d", created)); lines != 0 {
		t.Fatalf("the outbox logged %d publish failures of event %d at ERROR while its copy waited, want none:\n%s",
			lines, created, logged.String())
	}

	// The listener answers again: the mention is sent, the copy behind it is skipped, and the
	// event publishes with no copy of it recorded for the session.
	listener.answer(session, answersStored)
	dueIntent(t, rig.database, intents[1].ID)
	awaitFiring(t, timers, fmt.Sprintf("the comment's event %d published once its mention was sent", created), func() bool {
		return publishedAt(t, rig.database, created) != nil
	})
	destinations, attempts := publishedDestinations(t, rig.database, created)
	if attempts != 0 {
		t.Fatalf("the published event counted %d attempt(s), want none: every pass of its wait was a hold", attempts)
	}
	if reached := agentTopics(destinations); len(reached) != 0 {
		t.Fatalf("the comment's event reached %v, want no session's own subject: the mention delivered the comment "+
			"to %s and the copy behind it was skipped", reached, session)
	}
	if copies := countOfCopies(listener.lanes.of(session), envelopeKey(created)); copies != 0 {
		t.Fatalf("%s's subject holds %d copies of the comment's event, want none beside the mention it was sent",
			session, copies)
	}
}

func TestFailedExplicitMentionFallbackKeepsItsDeliberateOrder(t *testing.T) {
	t.Parallel()
	const session = "s-failed-mention-fallback"
	const target = "session:" + session
	const fallbackBody = "An explicit mention of the route's session."
	ctx := t.Context()
	listener := newStandInListener(t, map[string]string{session: answersModeRefused}, nil)
	rig := newRelayRig(t, listener)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`update issues set route = $2 where key = $1`, relayIssue, target)
	routinePost := rig.mention(t, "An ordinary issue comment for the route.", nil)
	routineEvent := eventOfPost(t, rig.database, "comment.created", routinePost)
	box := holding(t, rig.deps(t))
	run := func() {
		t.Helper()
		end, err := scanBatch(ctx, box.deps, unfenced{}, box.instance)
		if err != nil || end.fenced || end.natsLost {
			t.Fatalf("scan batch = %+v, %v", end, err)
		}
	}
	rig.published.setRefuse(func(item contracts.Envelope) error {
		if to, _ := subjectnames.AgentSession(item.Topic); to == session && item.EventID == envelopeKey(routineEvent) {
			return fmt.Errorf("the ordinary route is unavailable")
		}
		return nil
	})
	run()
	if attempts, due := nextAttempt(t, rig.database, routineEvent); attempts != 1 || due == nil ||
		publishedAt(t, rig.database, routineEvent) != nil {
		t.Fatalf("ordinary route event has attempts=%d due=%v; want a real pending back-off", attempts, due)
	}
	exec(`update events set next_attempt_at = now() + interval '1 hour' where id = $1`, routineEvent)

	comment := rig.mention(t, fallbackBody, nil, target)
	mention := requireCommittedIntents(t, rig.database, comment, 1)[0]
	fallbackEvent := eventOfPost(t, rig.database, "comment.created", comment)
	if outcome, err := rig.relay(ctx, mention, nil, model.Fence{}); err != nil || !outcome.Settled || outcome.State != model.IntentFailed {
		t.Fatalf("the real mention relay returned %+v, %v; want the listener's terminal refusal", outcome, err)
	}
	listener.answer(session, answersStored)
	message := createdID(t, "later deliberate message", dispatchAs(t, rig.handler, http.MethodPost,
		"/api/v1/issues/"+relayIssue+"/messages", map[string]any{"target": target, "delivery": "steer", "body": "Later mail."}))
	later := requireCommittedIntents(t, rig.database, message, 1)[0]

	var reachedFallback atomic.Bool
	rig.published.setRefuse(func(item contracts.Envelope) error {
		if to, _ := subjectnames.AgentSession(item.Topic); to == session && item.EventID == envelopeKey(fallbackEvent) {
			reachedFallback.Store(true)
			return fmt.Errorf("the fallback destination did not acknowledge")
		}
		return nil
	})
	run()
	if got := intentByID(t, rig.database, later.ID); !reachedFallback.Load() || got.State != model.IntentPending ||
		got.FirstTriedAt != nil || len(listener.sendsUnder(later.DedupeID)) != 0 {
		t.Fatalf("fallback attempted=%t; later deliberate mail=%+v sends=%v; want the fallback tried first and the later mail still untried",
			reachedFallback.Load(), got, listener.sendsUnder(later.DedupeID))
	}
	var owesRecipient bool
	if err := rig.database.Pool.QueryRow(ctx, `select $2 = any(owed_keys) from events where id = $1`,
		fallbackEvent, contracts.LegacyAgentSubject(session)).Scan(&owesRecipient); err != nil || !owesRecipient {
		t.Fatalf("failed fallback owes the deliberate recipient=%t, error=%v", owesRecipient, err)
	}

	broker := startMentionCopyBroker(t)
	window := broker.WindowUntil(unfenced{}.Deadline)
	rig.published.setRefuse(func(item contracts.Envelope) error {
		if to, _ := subjectnames.AgentSession(item.Topic); to == session && item.EventID == envelopeKey(fallbackEvent) {
			select {
			case err := <-window.PublishAsync(item):
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	dueNow(t, rig.database, fallbackEvent)
	dueNow(t, rig.database, *later.EventID)
	run()
	lane := listener.lanes.of(session)
	fallbackIndex := indexOf(lane, envelopeKey(fallbackEvent))
	laterIndex := indexOf(lane, sendOf(later.DedupeID))
	if fallbackIndex < 0 || laterIndex <= fallbackIndex ||
		lane[fallbackIndex].key != contracts.AgentSendDedupeKey(session, mention.DedupeID) ||
		countOfCopies(lane, envelopeKey(routineEvent)) != 0 {
		t.Fatalf("session stored %+v; want the failed mention's fallback under its dedupe key, then the deliberate message", lane)
	}

	run()
	subject := contracts.LegacyAgentSubject(session)
	if count := storedCopies(t, broker, subject); count != 1 {
		t.Fatalf("JetStream holds %d copies on %s after another scan, want exactly one", count, subject)
	}
	raw, err := broker.JS().GetLastMsg(testnatsstream.NotificationsStream, subject)
	if err != nil {
		t.Fatalf("read the recovered JetStream copy on %s: %v", subject, err)
	}
	var recovered contracts.Envelope
	if err := json.Unmarshal(raw.Data, &recovered); err != nil {
		t.Fatalf("decode the recovered JetStream copy: %v", err)
	}
	if raw.Subject != subject || recovered.Topic != subject || recovered.Source != "dispatch" ||
		recovered.EventID != envelopeKey(fallbackEvent) || recovered.SourceEventID != fmt.Sprint(fallbackEvent) ||
		recovered.DedupeKey != contracts.AgentSendDedupeKey(session, mention.DedupeID) ||
		recovered.DispatchDeliberate == 0 || recovered.DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate {
		t.Fatalf("unexpected stored fallback on %s: %+v", raw.Subject, recovered)
	}
	var source model.Event
	if err := json.Unmarshal([]byte(recovered.Payload), &source); err != nil {
		t.Fatalf("decode the fallback's source event: %v", err)
	}
	if source.ID != fallbackEvent || source.Type != "comment.created" ||
		model.StoredPayloadString(source.Payload, "id") != comment || model.StoredPayloadString(source.Payload, "body") != fallbackBody {
		t.Fatalf("stored fallback source = %+v, want the original comment %s and its body", source, comment)
	}
	t.Logf("JetStream sequence %d holds one deliberate copy of event %s on %s under %s", raw.Sequence, recovered.EventID, raw.Subject, recovered.DedupeKey)
}

func TestRoutineEventDebtDoesNotHoldDeliberateDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		debt      string
		persisted bool
	}{
		{name: "readable control"},
		{name: "recipient lookup in a batch", debt: "any-session"},
		{name: "owner topic in a batch", debt: "topic-family"},
		{name: "legacy recipient debt on reload", debt: "any-session", persisted: true},
		{name: "legacy topic debt on reload", debt: "topic-family", persisted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream, rig, box, scan := newDeliberateDebtRig(t)
			const session = "S"
			const target = "session:" + session
			author := model.Actor{Kind: "session", ID: session}
			spec := seedSpec(t, rig.database, relayIssue, author, []model.Actor{author})
			earlier := rig.mention(t, "An ordinary issue comment reaching the document author.", nil)
			earlierEvent := eventOfPost(t, rig.database, "comment.created", earlier)
			later := writeDebtTestMessage(t, rig, target, "Later deliberate mail.")
			if later.EventOwner != "issue:"+relayIssue || later.Target != target ||
				later.EventID == nil || earlierEvent >= *later.EventID {
				t.Fatalf("earlier event %d and later intent %+v must be ordered on the same issue", earlierEvent, later)
			}
			switch tc.debt {
			case "any-session":
				breakDocumentCredits(t, rig.database, spec)
			case "topic-family":
				setDeliberateDebtSubjects(t, stream, dispatchTopicPrefix)
			}
			if tc.persisted {
				execDebtTest(t, rig, `update events set published_at = now() where id = $1`, *later.EventID)
			}
			scan()
			failed := readEventRow(t, rig.database, earlierEvent)
			if tc.debt != "" {
				owed, _, _, _ := eventRecord(t, rig.database, earlierEvent)
				if failed.publishedAt != nil || failed.nextAttempt == nil || failed.attempts != 1 ||
					(!slices.Contains(owed, tc.debt) && !slices.Contains(owed, "routine-target:"+tc.debt)) {
					t.Fatalf("earlier event %d = %+v, owes %q; want real pending %s debt", earlierEvent, failed, owed, tc.debt)
				}
				t.Logf("earlier event %d remains unpublished with persisted debt %q", earlierEvent, owed)
			}
			if tc.persisted {
				execDebtTest(t, rig, `
					update events
					set owed_keys = array[$2::text],
					    owed_seq = (select last_seq from issues where key = $3)
					where id = $1`, earlierEvent, tc.debt, relayIssue)
				runDebtIntentPass(t, box)
			}
			requireDebtTestSend(t, rig, later)
			if tc.debt != "" {
				if publishedAt(t, rig.database, earlierEvent) != nil {
					t.Fatal("the deliberate message went only after the ordinary event published")
				}
				if tc.debt == "any-session" {
					execDebtTest(t, rig, `update artifact_versions
						set authors = '[{"kind":"session","id":"S"}]'::jsonb where artifact_id = $1`, spec)
				} else {
					setDeliberateDebtSubjects(t, stream, "")
				}
				dueNow(t, rig.database, earlierEvent)
				scan()
			}
			if row := readEventRow(t, rig.database, earlierEvent); row.publishedAt == nil {
				t.Fatalf("ordinary event %d did not finish after recovery: %+v", earlierEvent, row)
			}
			subject := contracts.LegacyAgentSubject(session)
			var keys []string
			for _, raw := range streamMessages(t, stream.reader) {
				if raw.Subject == subject {
					var item contracts.Envelope
					if err := json.Unmarshal(raw.Data, &item); err != nil {
						t.Fatal(err)
					}
					keys = append(keys, item.DedupeKey)
				}
			}
			routineKey, deliberateKey := envelopeKey(earlierEvent), contracts.AgentSendDedupeKey(session, later.DedupeID)
			if len(keys) != 2 || !slices.Contains(keys, routineKey) || !slices.Contains(keys, deliberateKey) {
				t.Fatalf("JetStream holds %v for %s; want one ordinary copy under %q and one deliberate send under %q",
					keys, subject, routineKey, deliberateKey)
			}
		})
	}
}

func TestIncompleteRoutineLookupKeepsExactDeliberateDebt(t *testing.T) {
	t.Parallel()
	stream, rig, box, scan := newDeliberateDebtRig(t)
	const session, other = "S", "other-s"
	const target = "session:" + session
	author := model.Actor{Kind: "session", ID: session}
	spec := seedSpec(t, rig.database, relayIssue, author, []model.Actor{author})
	comment := rig.mention(t, "An explicit mention beside a broken routine lookup.", nil, target)
	earlier := requireCommittedIntents(t, rig.database, comment, 1)[0]
	breakDocumentCredits(t, rig.database, spec)
	setDeliberateDebtSubjects(t, stream, "notifications.agent.")
	scan()
	attempted := intentByID(t, rig.database, earlier.ID)
	if attempted.State != model.IntentPending || attempted.FirstTriedAt == nil || attempted.LastError == nil {
		t.Fatalf("earlier mention = %+v; want its real JetStream send to have failed and left a retry", attempted)
	}
	setDeliberateDebtSubjects(t, stream, "")
	execDebtTest(t, rig, `update events set next_attempt_at = now() + interval '1 hour' where id = $1`, *earlier.EventID)
	execDebtTest(t, rig, `update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1`, earlier.ID)
	later := writeDebtTestMessage(t, rig, target, "Later mail to the same recipient.")
	unrelated := writeDebtTestMessage(t, rig, "session:"+other, "Mail to a different recipient.")
	execDebtTest(t, rig, `update events set published_at = now() where id = any($1::bigint[])`, []int64{*later.EventID, *unrelated.EventID})
	scan()

	owed, _, _, _ := eventRecord(t, rig.database, *earlier.EventID)
	if !slices.Contains(owed, contracts.LegacyAgentSubject(session)) ||
		(!slices.Contains(owed, "any-session") && !slices.Contains(owed, "routine-target:any-session")) {
		t.Fatalf("mixed event owes %q; want exact deliberate recipient and incomplete routine debt", owed)
	}
	runDebtIntentPass(t, box)
	if got, sends := intentByID(t, rig.database, later.ID), rig.listener.sendsUnder(later.DedupeID); got.State != model.IntentPending ||
		got.FirstTriedAt != nil || len(sends) != 0 {
		t.Fatalf("the later intent crossed exact deliberate debt: intent=%+v sends=%v", got, sends)
	}
	requireDebtTestSend(t, rig, unrelated)
	dueIntent(t, rig.database, earlier.ID)
	dueNow(t, rig.database, *earlier.EventID)
	scan()
	runDebtIntentPass(t, box)
	requireDebtTestSend(t, rig, earlier)
	requireDebtTestSend(t, rig, later)
	if count := storedCopies(t, stream.client, contracts.LegacyAgentSubject(session)); count != 2 ||
		publishedAt(t, rig.database, *earlier.EventID) != nil {
		t.Fatalf("JetStream holds %d copies on the session subject; want both explicit sends while the routine lookup still fails", count)
	}
}

func setDeliberateDebtSubjects(t *testing.T, stream sessionOrderRig, faultPrefix string) {
	t.Helper()
	ctx := t.Context()
	js, err := jetstream.New(stream.reader)
	if err != nil {
		t.Fatal(err)
	}
	notifications, err := js.Stream(ctx, testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	config := notifications.CachedInfo().Config
	if !config.AllowAtomicPublish {
		t.Fatal("UNKNOWN: the stream lost atomic publishing before the subject update")
	}
	config.Subjects = slices.Clone(stream.capturing)
	if faultPrefix != "" {
		config.Subjects = slices.DeleteFunc(config.Subjects, func(subject string) bool {
			return strings.HasPrefix(subject, faultPrefix)
		})
		if len(config.Subjects) == len(stream.capturing) {
			t.Fatalf("UNKNOWN: the stream had no subjects under %q", faultPrefix)
		}
	}
	updated, err := js.UpdateStream(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if !updated.CachedInfo().Config.AllowAtomicPublish {
		t.Fatal("UNKNOWN: the stream lost atomic publishing during the subject update")
	}
}

func newDeliberateDebtRig(t *testing.T) (sessionOrderRig, *relayRig, *Outbox, func()) {
	t.Helper()
	stream := newSessionOrderRig(t)
	listener := newStandInListener(t, map[string]string{"S": answersStored, "other-s": answersStored}, nil)
	endpoint := oldHoldListener(t, listener, stream.js)
	handler, background := relayAPI(t, stream.database, stream.broker, endpoint)
	rig := &relayRig{
		database: stream.database, broker: stream.broker, handler: handler,
		relay: background.RelayIntent, listener: listener,
	}
	execDebtTest(t, rig, `update issues set route = null where key = $1`, relayIssue)
	authority := roleRig{client: stream.client, conn: stream.client.Connection(), database: stream.database}
	authority.serveDeliveryAuthority(t, nil)
	deps := rig.deps(t)
	deps.Publisher, deps.ControllerDeliveryGate = stream.client, true
	box := holding(t, deps)
	return stream, rig, box, func() {
		t.Helper()
		end, err := scanBatch(t.Context(), box.deps, unfenced{}, box.instance)
		if err != nil || end.fenced || end.natsLost {
			t.Fatalf("scan event batch = %+v, %v", end, err)
		}
	}
}

func execDebtTest(t *testing.T, rig *relayRig, sql string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func writeDebtTestMessage(t *testing.T, rig *relayRig, target, body string) model.DeliveryIntent {
	t.Helper()
	post := createdID(t, body, dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/messages",
		map[string]any{"target": target, "delivery": "steer", "body": body}))
	return requireCommittedIntents(t, rig.database, post, 1)[0]
}

func runDebtIntentPass(t *testing.T, box *Outbox) {
	t.Helper()
	if _, failed, fenced, _ := box.relayDueIntents(t.Context(), unfenced{}, false); failed || fenced {
		t.Fatalf("intent pass failed=%v fenced=%v", failed, fenced)
	}
}

func requireDebtTestSend(t *testing.T, rig *relayRig, intent model.DeliveryIntent) {
	t.Helper()
	got := intentByID(t, rig.database, intent.ID)
	sends := rig.listener.sendsUnder(intent.DedupeID)
	if got.State != model.IntentSent || len(sends) != 1 || sends[0].answered != sendStored || sends[0].session != intent.Addressee {
		t.Fatalf("deliberate intent %s = %+v, sends = %v; want exactly one JetStream-acknowledged send to %s",
			intent.ID, got, sends, intent.Addressee)
	}
}

func startMentionCopyBroker(t *testing.T) *envoybustest.Client {
	t.Helper()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the outbox publisher to JetStream: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	return client
}

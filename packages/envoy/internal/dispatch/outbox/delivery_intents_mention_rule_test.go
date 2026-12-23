package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestASessionWhoseMentionFailsGetsItsOtherCopyAfterTheIntent(t *testing.T) {
	t.Parallel()
	const session = "s-d4"
	mentioned := model.Actor{Kind: "session", ID: session}
	alice := model.Actor{Kind: "user", ID: "alice"}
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
	documentCredit := func(t *testing.T, rig *relayRig) map[string]any {
		claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: "s-d4-claimant"})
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
		name    string
		seed    func(t *testing.T, rig *relayRig) map[string]any
		refused bool
	}{
		{name: "a follower whose mention fails", seed: follower, refused: true},
		{name: "a follower whose mention is sent", seed: follower},
		{name: "the claimant whose mention fails", seed: claimant, refused: true},
		{name: "the claimant whose mention is sent", seed: claimant},
		{name: "the route whose mention fails", seed: route, refused: true},
		{name: "the route whose mention is sent", seed: route},
		{name: "a document credit whose mention fails", seed: documentCredit, refused: true},
		{name: "a document credit whose mention is sent", seed: documentCredit},
		{name: "a thread leaver whose mention fails", seed: threadLeaver, refused: true},
		{name: "a thread leaver whose mention is sent", seed: threadLeaver},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answer := answersStored
			if row.refused {
				answer = answersModeRefused
			}
			listener := newStandInListener(t, map[string]string{session: answer}, nil)
			rig := newRelayRig(t, listener)
			comment := rig.mention(t, "s-d4, keep the current order.", row.seed(t, rig), "session:"+session)
			intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
			created := eventOfPost(t, rig.database, "comment.created", comment)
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

			rig.runRelay(t, nil)
			settled := awaitIntentSettled(t, rig.database, intent.ID)
			waitFor(t, fmt.Sprintf("the comment's event %d published", created), func() bool {
				return publishedAt(t, rig.database, created) != nil
			})

			key := model.CommentMentionIdempotencyKey(comment, "session:"+session, "steer")
			lane := listener.lanes.of(session)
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

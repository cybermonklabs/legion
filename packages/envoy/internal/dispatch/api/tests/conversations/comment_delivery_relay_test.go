//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func unclaimedPending(t *testing.T, database *store.Store, commentID, target string) bool {
	t.Helper()
	var unclaimed bool
	if err := database.Pool.QueryRow(context.Background(), `
		select state = 'pending' and claimed_at is null from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = 1
	`, commentID, target).Scan(&unclaimed); err != nil {
		t.Fatalf("read the attempt of %s for %s: %v", commentID, target, err)
	}
	return unclaimed
}

func claimedPending(t *testing.T, database *store.Store, commentID, target string) bool {
	t.Helper()
	var claimed bool
	if err := database.Pool.QueryRow(context.Background(), `
		select state = 'pending' and not `+model.DeliveryClaimFreeSQL+` from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = 1
	`, commentID, target).Scan(&claimed); err != nil {
		t.Fatalf("read the attempt of %s for %s: %v", commentID, target, err)
	}
	return claimed
}

// The listener calls a mention's send makes - the recheck and the send itself, each up to the
// listener client's window - run after the comment's response. A comment mentioning three
// sessions whose sends are all held answers while they are held, with its attempts pending, and
// they settle once the sends are released. The server's clock is held (clocktest.Held), so no
// window of the listener client's ends a held send: it ends only when the test releases it, a
// comment that waited for its sends would not answer at all, and no clock decides the verdict.
func TestMentionSendsRunAfterTheCommentHasAnswered(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := apitest.NewMentionListenerOn(t, clock.Now)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clock, Relay: true})
	release := state.Hold("s1", "s2", "s3")
	defer release()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mentions after the answer", "before")

	answered := apitest.PostMentionedCommentInBackground(t, handler, issue.Key, map[string]any{
		"body":     "All three of you.",
		"mentions": []map[string]any{{"target": "session:s1"}, {"target": "session:s2"}, {"target": "session:s3"}},
	})
	created := apitest.DecodeMentionedComment(t, testwait.Receive(t,
		"the comment's answer while its three mention sends are held at the listener", answered))
	if len(created.Deliveries) != 3 {
		t.Fatalf("the create answered deliveries %#v, want the three attempts", created.Deliveries)
	}
	for _, attempt := range created.Deliveries {
		if attempt.State != "pending" || attempt.Attempt != 1 {
			t.Fatalf("the create answered attempt %#v, want attempt 1 pending", attempt)
		}
	}
	for range 3 {
		state.AwaitSend(t)
	}

	release()
	settled := testserver.SettledCommentDeliveries(t, database, created.ID)
	if len(settled) != 3 || !apitest.AllSent(settled) {
		t.Fatalf("attempts once the sends were released = %#v, want all three sent", settled)
	}
}

// One recipient gets the comments it is mentioned in in the order they were accepted, also when
// one names it by role and the next by session: both resolve to the same session, so both copies
// go under that session's key, and the relay makes one send of a key at a time, in the owner's
// order (dispatch://INFRA-7343). While the first comment's send is held at the listener, the
// second comment's attempt waits under the claim its write committed, and no send of it is made.
//
// The server's clock is held (clocktest.Held), so no window of the listener client's ends the
// held send, or the role lookup the relay makes before it, before the test releases it: either
// cut short would leave the first comment's copy keyed by the role rather than by s1.
func TestMentionSendsReachOneRecipientInTheOrderItsCommentsWereAccepted(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := apitest.NewMentionListenerOn(t, clock.Now)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clock, Relay: true})
	release := state.Hold("s1")
	defer release()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mentions in order", "before")

	first := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "first", "mentions": []map[string]any{{"target": "role:reviewer"}},
	}))
	if session := state.AwaitSend(t); session != "s1" {
		t.Fatalf("the first send went to %s, want s1", session)
	}
	second := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "second", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if !claimedPending(t, database, second.ID, "session:s1") {
		t.Fatal("the second comment's attempt is not held while the first's send to the same session is still held")
	}
	if sent := state.Sent(); len(sent) != 1 {
		t.Fatalf("sends while the first was still held = %#v, want the first alone", sent)
	}

	release()
	testserver.SettledCommentDeliveries(t, database, first.ID)
	testserver.SettledCommentDeliveries(t, database, second.ID)
	if sent := state.Sent(); len(sent) != 2 || !sent[0].Is("s1", "first") ||
		!sent[1].Is("s1", "second") {
		t.Fatalf("sends = %#v, want first then second, both to s1", sent)
	}
}

// A recipient whose send is held - a slow or unanswering session - does not hold back the
// sends to anyone else: the relay makes the first send of every chain of a pass at once, so the
// held one and the other go side by side (sendChains, dispatch://INFRA-7343). Both comments are
// written before the relay beside the server starts, so one pass of it carries both: an event
// written after a pass began waits for that pass, which is the order the outbox keeps and no
// recipient's doing.
//
// The server's clock is held (clocktest.Held), so no window of the listener client's ends the
// held send before the test releases it.
func TestABlockedMentionRecipientDoesNotHoldBackAnother(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := apitest.NewMentionListenerOn(t, clock.Now)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clock,
	})
	release := state.Hold("s1")
	defer release()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A slow recipient", "before")

	blocked := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "For the slow one.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	other := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "For the other one.", "mentions": []map[string]any{{"target": "session:s2"}},
	}))
	testserver.RunRelayBeside(t, served)
	state.AwaitSend(t)
	if settled := testserver.WaitForCommentDeliveries(t, database, other.ID, "the other recipient's attempt sent", apitest.AllSent); settled[0].SessionID == nil ||
		*settled[0].SessionID != "s2" {
		t.Fatalf("the other recipient's attempt = %#v, want it sent to s2", settled)
	}
	if attempts := testserver.WaitForCommentDeliveries(t, database, blocked.ID, "the held attempt", func([]model.CommentDelivery) bool {
		return true
	}); len(attempts) != 1 || attempts[0].State != "pending" {
		t.Fatalf("the held recipient's attempt = %#v, want it still pending behind its held send", attempts)
	}

	release()
	if settled := testserver.SettledCommentDeliveries(t, database, blocked.ID); !apitest.AllSent(settled) {
		t.Fatalf("the held recipient's attempt once released = %#v, want it sent", settled)
	}
}

func lapsedStore(t *testing.T) (*store.Store, time.Duration) {
	t.Helper()
	lapse := claimLapseSpans * claimRunSpan(t)
	seconds := int64(lapse / time.Second)
	want := fmt.Sprintf("%d seconds", seconds)
	lapsed := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams[model.DeliveryClaimLapseSetting] = want
	})
	var setting string
	var judged float64
	if err := lapsed.Pool.QueryRow(context.Background(), `
		select coalesce(current_setting('`+model.DeliveryClaimLapseSetting+`', true), ''),
		       extract(epoch from `+model.DeliveryClaimLapseInterval+`)::float8
	`).Scan(&setting, &judged); err != nil {
		t.Fatalf("read the claim lease back on the row's own pool: %v", err)
	}
	if setting != want || judged != float64(seconds) {
		t.Fatalf("the row's own pool reads %s = %q and judges claims on a lease of %v s, want %q and %d s",
			model.DeliveryClaimLapseSetting, setting, judged, want, seconds)
	}
	return lapsed, lapse
}

const claimLapseSpans = 4

func claimRunSpan(t *testing.T) time.Duration {
	t.Helper()
	left := apitest.PastAnyRun
	if end, bounded := testwait.GiveUpAt(t); bounded {
		left = time.Until(end)
	}
	return min((left+time.Second-1)/time.Second*time.Second, model.MentionSweepWindow/8)
}

func ageAttempts(t *testing.T, database *store.Store, commentIDs ...string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set created_at = created_at - `+model.DeliveryClaimLapseInterval+` - interval '1 second'
		where comment_id = any($1)
	`, commentIDs); err != nil {
		t.Fatalf("age the attempts: %v", err)
	}
}

// A person's Retry of a mention whose first attempt the relay has not sent opens the attempt that
// is sent: of the pending intents of one mention the relay sends the newest, the one the Retry
// added (D2's newest rule). The attempt the Retry overtook is the comment's own, written with it;
// the relay settles it failed as superseded with its claim given back, committing its
// comment.delivery receipt with that settle, and the recipient is handed one copy.
//
// The relay's send of the comment before it is stalled at the listener, so the retried comment's
// intents wait behind it on the recipient's key. The listener client's window is pastTheRun, so
// that stalled send misses no window however long the row takes, and the server runs on the real
// clock: the Retry's own request waits for the relay's outcome of the attempt it opened, a wait
// a held clock would never end (awaitRelayOutcome, dispatch://INFRA-7343).
func TestARetryWhileTheFirstAttemptIsQueuedLeavesTheRecipientOneCopy(t *testing.T) {
	t.Parallel()
	listener, state := apitest.NewMentionListener(t)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, EnvoyTimeout: apitest.PastTheRun, Clock: clock.Real(), Relay: true,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A retried mention", "before")
	reached, release := state.Stall("s1")
	defer release()

	apitest.PostMentionOfS1(t, handler, issue.Key, "first")
	testwait.Receive(t, "the first comment's send to reach the listener, which stalls it", reached)
	retried := apitest.PostMentionOfS1(t, handler, issue.Key, "retried")
	if !claimedPending(t, database, retried, "session:s1") {
		t.Fatal("the attempt waiting behind the stalled send is not held by the claim its write committed")
	}

	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/comments/"+retried+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the mention: status=%d body=%s", retry.Code, retry.Body.String())
	}

	release()
	settled := testserver.SettledCommentDeliveries(t, database, retried)
	if len(settled) != 2 || settled[0].Attempt != 1 || settled[1].Attempt != 2 {
		t.Fatalf("the retried mention's attempts = %#v, want its first and the Retry's", settled)
	}
	if settled[0].State != "failed" || settled[0].Error == nil ||
		!strings.Contains(*settled[0].Error, "superseded") {
		t.Fatalf("the attempt the Retry overtook = %#v, want it failed as superseded", settled[0])
	}
	if settled[1].State != "sent" {
		t.Fatalf("the Retry's attempt = %#v, want it sent", settled[1])
	}
	if !apitest.UnclaimedSettled(t, database, retried, "session:s1", 1) {
		t.Fatal("the superseded attempt kept the claim its queued send held")
	}
	if receipts, row := apitest.CommentDeliveryReceipts(t, database, retried, "session:s1", 1),
		apitest.CommentAttemptRow(t, database, retried, "session:s1", 1); receipts != row {
		t.Fatalf("the comment.delivery receipts of the attempt the Retry overtook = %q, want the one receipt %q its settle appended",
			receipts, row)
	}
	var oneCommit bool
	if err := database.Pool.QueryRow(context.Background(), `
		select r.created_at = i.settled_at
		from events r
		join delivery_intents i on i.post_kind = 'comment' and i.post_id::text = $1 and i.target = 'session:s1' and i.attempt = 1
		where r.type = 'comment.delivery' and r.payload ->> 'comment_id' = $1
		  and r.payload ->> 'target' = 'session:s1' and (r.payload ->> 'attempt')::int = 1
	`, retried).Scan(&oneCommit); err != nil {
		t.Fatalf("read the overtaken attempt's receipt beside its intent: %v", err)
	}
	if !oneCommit {
		t.Fatal("the overtaken attempt's receipt was not committed with the settle that moved it out of pending")
	}
	if sent := state.Sent(); len(sent) != 2 || sent[0].Body != "first" || sent[1].Body != "retried" {
		t.Fatalf("sends = %#v, want the first comment's copy, stalled at the listener, and the Retry's one copy of the retried comment", sent)
	}
}

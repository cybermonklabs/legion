//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestTheSweepLeavesARelease1PostAlone: while this build serves one database beside a later
// release that keeps direct messages as comments, the delivery sweep leaves every row only that
// release writes as it found it, and a batch of them holds back nothing behind it.
//
// The later release's rows are written by SQL, comments_one_owner_or_session dropped in the test's own
// database: a batch's worth of direct posts (comments with no issue and no document) to s1, each
// with its mention, its owed attempt - with no claim on every other post and one that lapsed on
// the rest - and its intent, which the undeliverable pass would read as attempts whose document is
// gone; a post it carried from messages into comments (a comment and a message of one id, with no
// comment.created) whose first attempt a later one delivered, which the superseded pass would
// settle; the comment side it mirrored of a message of this build, under a comment.created of
// its own and a message intent of this build, whose mention is gone; and two replies to s1 in the
// carried thread, each a comment and a message of one id with a comment.created of its own, its
// mention in steer and its attempt 1 pending under its comment intent. This build's relay sends
// each reply's attempt 1, and that release mirrors it, sent, to the message side; only then does a
// message Retry of this build in aside, through its route, open message attempt 2 under a message
// intent of its own, which that release mirrors on the comment side, and both claims of attempt 2
// lapse. Behind the direct posts in the undeliverable pass's order stands an attempt of this build
// on the issue whose comment no longer holds its mention.
//
// After three passes of the sweep this build's relay sends what is due. The attempt of this build
// is settled failed with its cause, and every one of the later release's rows reads as it did. The
// listener was sent each reply's attempt 1 once, under its comment intent's key, and its message
// attempt 2 once, under its message intent's key, and nothing else; and the sweep's reads scan none
// of comments, messages or events whole. A superseded attempt of this build that a message intent
// comes to name between the superseded pass's read and its settle is left as it was, and so is an
// attempt of this build whose mention is gone that a message intent comes to name between the
// undeliverable pass's read and its settle. A batch of the later release's carried posts, first in
// the superseded pass's order, holds back no superseded attempt of this build behind them: the pass
// settles it failed with its cause and leaves the carried posts' rows as they were.
func TestTheSweepLeavesARelease1PostAlone(t *testing.T) {
	t.Parallel()
	t.Run("a superseded attempt a message intent names after the read", func(t *testing.T) {
		t.Parallel()
		commits := storetest.NewCommitBetweenReads("from comment_deliveries d")
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), Tracer: commits})
		rig := testserver.SweepRig{T: t, Database: database}
		issue := testserver.CreateTestIssue(t, handler, "SUPERSEDED", "A superseded attempt")
		comment := rig.SupersededAttempt(issue)
		before := storetest.LaterReleaseRows(t, database, []string{comment}, storetest.PostCommentSideReads...)
		commits.Arm(func() { rig.NameAttemptByMessageIntent(issue, comment, 1) })
		if err := api.ServerSettleSupersededMentionsForTest(served, context.Background()); err != nil {
			t.Fatalf("the sweep's superseded pass: %v", err)
		}
		if !commits.Fired() {
			t.Fatal("the message intent did not commit at the end of the superseded pass's read")
		}
		after := storetest.LaterReleaseRows(t, database, []string{comment}, storetest.PostCommentSideReads...)
		if !maps.Equal(after, before) {
			t.Errorf("the superseded pass settled the attempt a message intent came to name after its read:\n%s",
				storetest.LaterReleaseDiff(before, after))
		}
	})
	t.Run("an undeliverable attempt a message intent names after the read", func(t *testing.T) {
		t.Parallel()
		commits := storetest.NewCommitBetweenReads("from comment_deliveries d")
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), Tracer: commits})
		rig := testserver.SweepRig{T: t, Database: database}
		issue := testserver.CreateTestIssue(t, handler, "GONE", "An attempt whose mention is gone")
		gone := rig.StrandMentions(issue, 1, "9 minutes", false)[0]
		before := storetest.LaterReleaseRows(t, database, []string{gone}, storetest.PostCommentSideReads...)
		commits.Arm(func() { rig.NameAttemptByMessageIntent(issue, gone, 1) })
		if err := api.ServerSettleUndeliverableForTest(served, context.Background()); err != nil {
			t.Fatalf("the sweep's undeliverable pass: %v", err)
		}
		if !commits.Fired() {
			t.Fatal("the message intent did not commit at the end of the undeliverable pass's read")
		}
		after := storetest.LaterReleaseRows(t, database, []string{gone}, storetest.PostCommentSideReads...)
		if !maps.Equal(after, before) {
			t.Errorf("the undeliverable pass settled the attempt a message intent came to name after its read:\n%s",
				storetest.LaterReleaseDiff(before, after))
		}
	})
	t.Run("a batch of the later release's superseded attempts ahead of one of this build", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
		(*api.ServerSweepBatchForTest(served)) = 2
		rig := testserver.SweepRig{T: t, Database: database}
		issue := testserver.CreateTestIssue(t, handler, "OVERTAKEN", "Superseded attempts of both releases")
		carried := make([]string, api.ServerSweepBatchSizeForTest(served))
		for index := range carried {
			carried[index] = rig.LaterCarriedPost(issue, "20 minutes")
		}
		comment := rig.SupersededAttempt(issue)
		laterReleaseReads := slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
		before := storetest.LaterReleaseRows(t, database, carried, laterReleaseReads...)
		if err := api.ServerSettleSupersededMentionsForTest(served, ctx); err != nil {
			t.Fatalf("the sweep's superseded pass: %v", err)
		}
		var state, failure string
		if err := database.Pool.QueryRow(ctx, `
			select state, coalesce(error, '') from comment_deliveries where comment_id = $1 and attempt = 1
		`, comment).Scan(&state, &failure); err != nil {
			t.Fatalf("read the superseded attempt of this build: %v", err)
		}
		if state != "failed" || failure != conversations.PossiblySentSupersededTextForTest {
			t.Errorf("the superseded attempt of this build behind the carried posts reads %s with error %q, want failed with %q: "+
				"a batch of the later release's superseded attempts held it back", state, failure, conversations.PossiblySentSupersededTextForTest)
		}
		if after := storetest.LaterReleaseRows(t, database, carried, laterReleaseReads...); !maps.Equal(after, before) {
			t.Errorf("the later release's carried posts changed:\n%s", storetest.LaterReleaseDiff(before, after))
		}
	})
	ctx := context.Background()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	statements := &storetest.StatementArgsRecorder{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clocktest.Held(), Tracer: statements,
	})
	(*api.ServerSweepBatchForTest(served)) = 2
	rig := testserver.SweepRig{T: t, Database: database}
	issue := testserver.CreateTestIssue(t, handler, "LATER", "Beside a later release")
	rig.Exec(`alter table comments drop constraint comments_one_owner_or_session`)

	directs := rig.LaterDirectPosts(api.ServerSweepBatchSizeForTest(served), "10 minutes")
	carried := rig.LaterCarriedPost(issue, "12 minutes")
	gone := rig.StrandMentions(issue, 1, "9 minutes", false)[0]
	mirrored := rig.LaterMirroredMessage(issue, "8 minutes")
	replies := make([]string, 2)
	for index := range replies {
		replies[index] = rig.LaterMirroredReply(issue, carried, "10 minutes")
	}
	testserver.RelaySeededIntents(t, served, database, replies...)
	const mirrorMode = "aside"
	for _, reply := range replies {
		rig.MirrorCommentAttempt(reply, 1)
		retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+reply+"/deliveries",
			map[string]any{"delivery": mirrorMode}, "alice")
		if answered := apitest.DecodeBody[model.MessageDelivery](t, retry); retry.Code != http.StatusCreated || answered.Attempt != 2 {
			t.Fatalf("the message Retry in %s of the reply %s: status=%d body=%s, want 201 with attempt 2",
				mirrorMode, reply, retry.Code, retry.Body.String())
		}
		rig.MirrorMessageAttempt(reply, 2)
		rig.LapseAttemptClaims(reply, 2)
	}
	laterPosts := append(slices.Clone(directs), carried)
	laterReleaseReads := slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
	before := storetest.LaterReleaseRows(t, database, laterPosts, laterReleaseReads...)
	mirroredBefore := storetest.LaterReleaseRows(t, database, []string{mirrored}, storetest.PostCommentSideReads...)
	mirroredRetriesBefore := storetest.LaterReleaseRows(t, database, replies, mirroredRetryAttemptsRead)

	for pass := range 3 {
		if err := api.ServerSettleOwedDeliveriesForTest(served, ctx); err != nil {
			t.Fatalf("the sweep's pass %d: %v", pass+1, err)
		}
	}
	testserver.RelaySeededIntents(t, served, database, replies...)

	var state string
	var failure *string
	if err := database.Pool.QueryRow(ctx, `
		select state, error from comment_deliveries where comment_id = $1 and attempt = 1
	`, gone).Scan(&state, &failure); err != nil {
		t.Fatalf("read the attempt of this build whose mention is gone: %v", err)
	}
	if state != "failed" || failure == nil || *failure != conversations.UndeliverableMentionGoneForTest {
		t.Errorf("the attempt of this build behind the direct posts reads %s with error %v, want failed with %q: "+
			"a batch of the later release's attempts held it back", state, failure, conversations.UndeliverableMentionGoneForTest)
	}
	if after := storetest.LaterReleaseRows(t, database, laterPosts, laterReleaseReads...); !maps.Equal(after, before) {
		t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
	}
	if after := storetest.LaterReleaseRows(t, database, []string{mirrored}, storetest.PostCommentSideReads...); !maps.Equal(after, mirroredBefore) {
		t.Errorf("the comment side the later release mirrored of this build's message changed:\n%s",
			storetest.LaterReleaseDiff(mirroredBefore, after))
	}
	if after := storetest.LaterReleaseRows(t, database, replies, mirroredRetryAttemptsRead); !maps.Equal(after, mirroredRetriesBefore) {
		t.Errorf("the sweep or the relay took the attempt the later release mirrored of a Retry of this build:\n%s",
			storetest.LaterReleaseDiff(mirroredRetriesBefore, after))
	}
	for _, reply := range replies {
		var attempts string
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(attempt || ' ' || state, ', ' order by attempt) from comment_deliveries where comment_id = $1
		`, reply).Scan(&attempts); err != nil {
			t.Fatalf("read the comment attempts of the reply %s: %v", reply, err)
		}
		var intents []string
		for _, intent := range testserver.IntentsOf(t, database, reply) {
			intents = append(intents, fmt.Sprintf("%s attempt %d %s %s", intent.PostKind, intent.Attempt, intent.DedupeID, intent.State))
		}
		slices.Sort(intents)
		wantIntents := []string{
			"comment attempt 1 " + model.MessageIdempotencyKey(reply, "steer") + " sent",
			"message attempt 2 " + model.MessageIdempotencyKey(reply, mirrorMode) + " sent",
		}
		if want := "1 sent, 2 pending"; attempts != want {
			t.Errorf("after the sweep and the relay the reply %s has comment attempts %s, want %s: its own attempt "+
				"sent and the later release's mirror pending", reply, attempts, want)
		}
		if !slices.Equal(intents, wantIntents) {
			t.Errorf("after the sweep and the relay the reply's delivery intents are %q, want %q: the reply's own and "+
				"the message intent that names the mirror's", intents, wantIntents)
		}
	}
	var relayedKeys []string
	for _, reply := range replies {
		relayedKeys = append(relayedKeys, model.MessageIdempotencyKey(reply, "steer"), model.MessageIdempotencyKey(reply, mirrorMode))
	}
	slices.Sort(relayedKeys)
	if keys := apitest.KeysOf(sends); !slices.Equal(keys, relayedKeys) {
		t.Errorf("the listener was sent %v, want each reply's comment intent and message intent relayed once, %v", keys, relayedKeys)
	}

	reads := statements.Matching("from comment_deliveries d", "order by d.created_at")
	if len(reads) < 2 {
		t.Fatalf("the sweep ran %d reads of comment_deliveries, want the undeliverable pass's and the superseded pass's", len(reads))
	}
	for _, read := range reads {
		storetest.RequireNoScanOfPosts(t, "the sweep's read", apitest.PlanWithoutSeqScans(t, database, read.SQL, read.Args...), read.SQL)
	}
}

const mirroredRetryAttemptsRead = `select 'mirrored attempts', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id), '')
	from comment_deliveries r where r.comment_id = any($1::uuid[]) and r.attempt = 2`

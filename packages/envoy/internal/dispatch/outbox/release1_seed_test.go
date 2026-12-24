package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// laterDirectPost is the later release's direct post on agent:s-direct and the direct post whose
// first attempt a second one overtook.
type laterDirectPost struct {
	post, abandonedPost string
}

// seedLaterDirectPost writes a direct post to s-direct as the later release writes one: the
// comment with no issue and no document, its mention, its pending attempt, opened ten minutes ago
// with no claim, its comment.created published, and its intent on agent:s-direct, first tried a
// minute after the attempt opened and backed off an hour. Beside it goes a second direct post whose
// first attempt, with no claim, a second one overtook, with that second attempt's intent due.
func seedLaterDirectPost(t *testing.T, db *store.Store) laterDirectPost {
	t.Helper()
	author := laterJSON(t, laterAuthor)
	target := "session:" + laterDirect
	post := laterString(t, db, "the direct post", `
		insert into comments (issue_key, artifact_id, author, body) values (null, null, $1, 'A direct post to s-direct.')
		returning id::text
	`, author)
	laterExec(t, db, "the direct post's mention", `
		insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
	`, post, target)
	laterExec(t, db, "the direct post's attempt", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		values ($1, $2, 1, 'steer', $3, 'pending', null, now() - interval '10 minutes')
	`, post, target, laterDirect)
	var event int64
	if err := db.Pool.QueryRow(context.Background(), `
		insert into events (seq, type, actor, payload, notify, published_at)
		values (0, 'comment.created', $1, jsonb_build_object('id', $2::text, 'mentions', jsonb_build_array(
			jsonb_build_object('target', $3::text, 'delivery', 'steer'))), true, now())
		returning id
	`, author, post, target).Scan(&event); err != nil {
		t.Fatalf("seed the direct post's event: %v", err)
	}
	laterExec(t, db, "the direct post's intent, backed off", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, addressee, reason,
		                              delivery, dedupe_id, claimed_at, attempt_count, next_attempt_at, first_tried_at,
		                              last_error, created_at)
		select 'comment', $1, $2, 1, $3, 'agent:' || $4, $4, 'mention', 'steer', $5, d.claimed_at, 1,
		       now() + interval '1 hour', d.created_at + interval '1 minute', 'the listener was not up', d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, post, target, event, laterDirect, model.CommentMentionIdempotencyKey(post, target, "steer"))

	abandoned := laterString(t, db, "the direct post with an overtaken attempt", `
		insert into comments (issue_key, artifact_id, author, body) values (null, null, $1, 'A direct post retried.')
		returning id::text
	`, author)
	laterExec(t, db, "the retried direct post's mention and attempts", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer'))
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		values ($1, $2, 1, 'steer', $3, 'pending', null, now() - interval '20 minutes'),
		       ($1, $2, 2, 'steer', $3, 'pending', now(), now() - interval '5 minutes')
	`, abandoned, target, laterDirect)
	laterExec(t, db, "the retried direct post's intent, due", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', $1, $2, 2, 'agent:' || $3, $3, 'mention', 'steer', $4, d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 2
	`, abandoned, target, laterDirect, model.CommentMentionIdempotencyKey(abandoned, target, "steer"))
	return laterDirectPost{post: post, abandonedPost: abandoned}
}

// seedLaterDirectPostPastItsDay writes a direct post to s-past whose intent on agent:s-past, first
// tried a minute after its commit 30 hours ago, is past the day of an intent tried inside it and
// waits out a back-off, its attempt under the later release's claim, written now. It answers the
// post.
func seedLaterDirectPostPastItsDay(t *testing.T, db *store.Store) string {
	t.Helper()
	target := "session:" + laterPast
	post := laterString(t, db, "the direct post past its day", `
		insert into comments (issue_key, artifact_id, author, body) values (null, null, $1, 'A direct post to s-past.')
		returning id::text
	`, laterJSON(t, laterAuthor))
	laterExec(t, db, "the direct post's mention and its attempt", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer'))
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		values ($1, $2, 1, 'steer', $3, 'pending', now(), now() - interval '30 hours')
	`, post, target, laterPast)
	laterExec(t, db, "the direct post's intent, past its day", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, attempt_count, next_attempt_at, first_tried_at, last_error,
		                              created_at)
		select 'comment', $1, $2, 1, 'agent:' || $3, $3, 'mention', 'steer', $4, d.claimed_at, 1,
		       now() + interval '1 hour', d.created_at + interval '1 minute', 'the listener was not up', d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, post, target, laterPast, model.CommentMentionIdempotencyKey(post, target, "steer"))
	return post
}

// seedLaterCarriedPost writes a post the later release carried from messages into comments on
// T-1, to s-carried: the comment and the message of one id, with no comment.created, its mention,
// the message's two attempts and their copies on the comment side - the first pending under a
// claim that lapsed, the second the later release's new attempt, pending under a claim that
// lapsed later - and the new attempt's comment intent, due, on T-1's lane to s-carried.
func seedLaterCarriedPost(t *testing.T, db *store.Store) string {
	t.Helper()
	target := "session:" + laterCarried
	post := seedLaterCarriedRows(t, db, "s-carried, a message the later release carried into comments.", laterCarried)
	laterExec(t, db, "the carried post's attempts", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', now() - interval '20 minutes', now() - interval '20 minutes', $3),
		       ($1, 2, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes', $3)
	`, post, laterCarried, laterJSON(t, laterAuthor))
	laterCopyAttempts(t, db, post, target)
	laterExec(t, db, "the carried post's new attempt's intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		select 'comment', $1, $2, 2, 'issue:' || $3, $4, 'mention', 'steer', $5, d.claimed_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 2
	`, post, target, relayIssue, laterCarried, model.CommentMentionIdempotencyKey(post, target, "steer"))
	return post
}

// seedLaterCarriedPostClaimFree writes another post the later release carried into comments on
// T-1, to s-carried, whose message attempt 1, pending with no claim and opened ten minutes ago, is
// copied to the comment side and named by its comment intent, due with no claim, on T-1's lane to
// s-carried: but for that intent the adoption's message arm would owe the attempt. It answers the
// post.
func seedLaterCarriedPostClaimFree(t *testing.T, db *store.Store) string {
	t.Helper()
	target := "session:" + laterCarried
	post := seedLaterCarriedRows(t, db, "s-carried, a message the later release carried, its attempt claim-free.", laterCarried)
	laterExec(t, db, "the claim-free carried post's attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', null, now() - interval '10 minutes', $3)
	`, post, laterCarried, laterJSON(t, laterAuthor))
	laterCopyAttempts(t, db, post, target)
	laterExec(t, db, "the claim-free carried post's comment intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', $1, $2, 1, 'issue:' || $3, $4, 'mention', 'steer', $5, d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, post, target, relayIssue, laterCarried, model.CommentMentionIdempotencyKey(post, target, "steer"))
	return post
}

// seedLaterMovedRetry writes a direct message to session that the later release carried into
// comments - the comment with no issue and no document and the message of one id, with no
// comment.created, and a broadcast's copy where kind is broadcast - whose attempt 1 failed and
// whose new attempt 2 the later release opened with its comment intent and mirrored on the message
// side, its claim lapsed; then a Retry of this build in the same mode through the route, which
// resumes that pending attempt on the message side and commits its intent of kind, due, on
// agent:<session>, as the seed asserts. It answers the post.
func seedLaterMovedRetry(t *testing.T, db *store.Store, rig *relayRig, session, kind string) string {
	t.Helper()
	target := "session:" + session
	author := laterJSON(t, laterAuthor)
	body := session + ", a direct message the later release carried and retried."
	post := laterString(t, db, "the carried direct message", `
		insert into comments (issue_key, artifact_id, author, body) values (null, null, $1, $2) returning id::text
	`, author, body)
	var broadcast *string
	reason := "direct"
	if kind == model.IntentPostBroadcast {
		broadcast = new(laterString(t, db, "the broadcast", `
			insert into broadcasts (author, body, delivery) values ($1, $2, 'steer') returning id::text
		`, author, body))
		reason = model.IntentReasonBroadcast
	}
	laterExec(t, db, "the carried direct message's message and mention", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer'))
		insert into messages (id, author, body, target, broadcast_id) select id, author, body, $2, $3 from comments where id = $1
	`, post, target, broadcast)
	laterExec(t, db, "the carried direct message's attempts", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'failed', 'not sent: the listener refused it', now() - interval '30 minutes',
		        now() - interval '30 minutes', $3),
		       ($1, 2, 'steer', $2, 'pending', null, now() - interval '10 minutes', now() - interval '10 minutes', $3)
	`, post, session, author)
	laterCopyAttempts(t, db, post, target)
	laterExec(t, db, "the carried direct message's new attempt's comment intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		select 'comment', $1, $2, 2, 'agent:' || $3, $3, 'mention', 'steer', $4, d.claimed_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 2
	`, post, target, session, model.CommentMentionIdempotencyKey(post, target, "steer"))
	what := "the Retry of this build in steer of " + session + "'s carried message"
	if attempt := createdAttempt(t, what, dispatchAs(t, rig.handler, http.MethodPost,
		"/api/v1/messages/"+post+"/deliveries", map[string]any{"delivery": "steer"})); attempt != 2 {
		t.Fatalf("%s answered attempt %d, want 2: the later release's pending attempt, resumed", what, attempt)
	}
	var committed []model.DeliveryIntent
	for _, intent := range intentsOfPost(t, db, post) {
		if intent.PostKind != model.IntentPostComment {
			committed = append(committed, intent)
		}
	}
	key := model.MessageIdempotencyKey(post, "steer")
	if len(committed) != 1 || committed[0].PostKind != kind || committed[0].Reason != reason || committed[0].Attempt != 2 ||
		committed[0].EventOwner != "agent:"+session || committed[0].State != model.IntentPending || committed[0].DedupeID != key {
		t.Fatalf("%s committed the intents %+v, want one %s intent of attempt 2 on agent:%s, pending under %s",
			what, committed, kind, session, key)
	}
	return post
}

// seedLaterRetriesOfAReply writes the later release's reply on T-1 to s-taken in thread, a moved
// thread, whose attempt both builds' Retries name: the comment and the message of one id, its
// mention of s-taken and its comment.created, published; its attempt 1 failed on both sides; its
// attempt 2, a Retry of this build of the reply as a message, pending under its message intent,
// which was tried and waits out a back-off an hour out, and the later release's copy of it on the
// comment side; and that release's comment Retry in the same mode, which took that copy over as it
// writes a Retry: its claim, written now on both sides, and its comment intent of attempt 2, due.
// The reply has its comment.created, so only the intent the other side holds of attempt 2 makes
// each intent the later release's. It answers the reply.
func seedLaterRetriesOfAReply(t *testing.T, db *store.Store, rig *relayRig, thread string) string {
	t.Helper()
	target := "session:" + laterTaken
	author := laterJSON(t, laterAuthor)
	body := "s-taken, a reply in the moved thread that both builds retried."
	post := seedComment(t, db, relayIssue, laterAuthor, body, &thread)
	laterExec(t, db, "the reply's message and its mention", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer'))
		insert into messages (id, issue_key, author, body, target, in_reply_to)
		select id, issue_key, author, body, $2, $3 from comments where id = $1
	`, post, target, thread)
	created := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: laterAuthor,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: post, IssueKey: new(relayIssue), Author: laterAuthor, Body: body, ReplyTo: &thread,
			Mentions: []model.Mention{{Target: target, Delivery: "steer", SessionID: new(laterTaken)}},
		}},
	})
	laterExec(t, db, "the reply's comment.created, published", `update events set published_at = now() where id = $1`, created.ID)
	laterExec(t, db, "the reply's attempts as messages, this build's Retry's pending", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'failed', 'not sent: the listener refused it', now() - interval '30 minutes',
		        now() - interval '30 minutes', $3),
		       ($1, 2, 'steer', $2, 'pending', null, now() - interval '20 minutes', now() - interval '20 minutes', $3)
	`, post, laterTaken, author)
	laterExec(t, db, "the Retry's message intent, backed off", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, attempt_count, next_attempt_at, first_tried_at, last_error,
		                              created_at)
		select 'message', d.message_id, $2, d.attempt, 'issue:' || $3, $4, 'direct', d.delivery, $5, d.claimed_at, 1,
		       now() + interval '1 hour', d.created_at, 'the listener was not up', d.created_at
		from message_deliveries d where d.message_id = $1 and d.attempt = 2
	`, post, target, relayIssue, laterTaken, model.MessageIdempotencyKey(post, "steer"))
	laterCopyAttempts(t, db, post, target)
	laterExec(t, db, "the later release's Retry of its copy of attempt 2: its claim on both sides and its comment intent", `
		with claim as (select now() as at),
		message_side as (
			update message_deliveries set claimed_at = (select at from claim) where message_id = $1 and attempt = 2
		),
		comment_side as (
			update comment_deliveries set claimed_at = (select at from claim) where comment_id = $1 and target = $2 and attempt = 2
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		select 'comment', $1, $2, 2, 'issue:' || $3, $4, 'mention', 'steer', $5, at from claim
	`, post, target, relayIssue, laterTaken, model.CommentMentionIdempotencyKey(post, target, "steer"))
	return post
}

// seedLaterCarriedMessageOwed writes a post the later release carried into comments on T-1, to
// s-moved, whose message attempt 1 is pending under a claim that lapsed, with no intent and no copy
// on the comment side: no comment intent names it, so the adoption's message arm owes it.
func seedLaterCarriedMessageOwed(t *testing.T, db *store.Store) string {
	t.Helper()
	post := seedLaterCarriedRows(t, db, "s-moved, a message the later release carried, its attempt owed.", laterMoved)
	laterExec(t, db, "the carried message's owed attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes', $3)
	`, post, laterMoved, laterJSON(t, laterAuthor))
	return post
}

// seedLaterCopyTheCommentArmOwes writes another carried post to s-carried whose first attempt is
// pending under a lapsed claim and whose second failed, on both sides: the comment side's first
// attempt stands and is owed, with no intent of its own, while the message side's is not its
// message's latest.
func seedLaterCopyTheCommentArmOwes(t *testing.T, db *store.Store) string {
	t.Helper()
	post := seedLaterCarriedRows(t, db, "s-carried, a second message the later release carried.", laterCarried)
	laterExec(t, db, "the second carried post's attempts", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', null, now() - interval '10 minutes', now() - interval '10 minutes', $3),
		       ($1, 2, 'steer', $2, 'failed', 'not sent: the listener refused it', now() - interval '9 minutes',
		        now() - interval '9 minutes', $3)
	`, post, laterCarried, laterJSON(t, laterAuthor))
	laterCopyAttempts(t, db, post, "session:"+laterCarried)
	return post
}

// seedLaterCarriedRows writes the comment on T-1 and the message of the same id, targeted at
// session, with the comment's mention of session, and answers their id.
func seedLaterCarriedRows(t *testing.T, db *store.Store, body, session string) string {
	t.Helper()
	post := seedComment(t, db, relayIssue, laterAuthor, body, nil)
	laterExec(t, db, "the carried post's message", `
		insert into messages (id, issue_key, author, body, target) select id, issue_key, author, body, $2 from comments where id = $1
	`, post, "session:"+session)
	laterExec(t, db, "the carried post's mention", `
		insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
	`, post, "session:"+session)
	return post
}

// laterCopyAttempts copies every attempt of message post to the comment side under target, every
// column as the message side holds it.
func laterCopyAttempts(t *testing.T, db *store.Store, post, target string) {
	t.Helper()
	laterExec(t, db, "the comment side's copies of the message's attempts", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, envelope_id,
		                                claimed_at, created_at, requested_by)
		select message_id, $2, attempt, delivery, session_id, state, error, envelope_id, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1
	`, post, target)
}

// seedLaterEdit writes the later release's edit of the carried post adding a mention of s-edited:
// the mention, its pending attempt, the comment.edited on T-1, still to be published, and the
// attempt's intent naming that event. It answers the event.
func seedLaterEdit(t *testing.T, db *store.Store, rig *relayRig, post string) int64 {
	t.Helper()
	target := "session:" + laterEdited
	laterExec(t, db, "the edit's mention and its attempt", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery, added_at) values ($1, $2, 'steer', now()))
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
		values ($1, $2, 1, 'steer', 'pending', now())
	`, post, target)
	edit := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.edited", Actor: laterAuthor,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: post, IssueKey: new(relayIssue), Author: laterAuthor, Body: "s-carried and s-edited, a carried message edited.",
			Mentions: []model.Mention{
				{Target: "session:" + laterCarried, Delivery: "steer", SessionID: new(laterCarried)},
				{Target: target, Delivery: "steer", SessionID: new(laterEdited)},
			},
		}},
	})
	laterExec(t, db, "the edit's intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, dedupe_id, claimed_at)
		select 'comment', $1, $2, 1, $3, 'issue:' || $4, $5, $6, 'mention', 'steer', $7, d.claimed_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, post, target, edit.ID, relayIssue, edit.Seq, laterEdited, model.CommentMentionIdempotencyKey(post, target, "steer"))
	return edit.ID
}

// seedLaterReply writes the later release's reply in the carried thread, to s-replied: the
// comment on T-1 and the message of one id, its mention, its pending attempt, its comment.created,
// published, and its intent, due. It answers the reply and the key its intent sends under.
func seedLaterReply(t *testing.T, db *store.Store, rig *relayRig, thread string) (string, string) {
	t.Helper()
	target := "session:" + laterReplied
	body := "s-replied, a reply in the carried thread."
	reply := seedComment(t, db, relayIssue, laterAuthor, body, &thread)
	laterExec(t, db, "the reply's message", `
		insert into messages (id, issue_key, author, body, target, in_reply_to)
		select id, issue_key, author, body, $2, $3 from comments where id = $1
	`, reply, target, thread)
	laterExec(t, db, "the reply's mention and its attempt", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer'))
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
		values ($1, $2, 1, 'steer', 'pending', now())
	`, reply, target)
	event := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: laterAuthor,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: reply, IssueKey: new(relayIssue), Author: laterAuthor, Body: body, ReplyTo: &thread,
			Mentions: []model.Mention{{Target: target, Delivery: "steer", SessionID: new(laterReplied)}},
		}},
	})
	laterExec(t, db, "the reply's event, published", `update events set published_at = now() where id = $1`, event.ID)
	key := model.CommentMentionIdempotencyKey(reply, target, "steer")
	laterExec(t, db, "the reply's intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, dedupe_id, claimed_at)
		select 'comment', $1, $2, 1, $3, 'issue:' || $4, $5, $6, 'mention', 'steer', $7, d.claimed_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, reply, target, event.ID, relayIssue, event.Seq, laterReplied, key)
	return reply, key
}

// seedLaterReplyRetry writes a Retry of this build of the reply as a message to s-replied, and the
// later release's mirror of its attempt: the message's attempt 2, pending, its message intent,
// due, and the comment side's copy of that attempt, every column as the message side holds it,
// both claims lapsed. It answers the intent.
func seedLaterReplyRetry(t *testing.T, db *store.Store, reply string) string {
	t.Helper()
	target := "session:" + laterReplied
	laterExec(t, db, "the Retry's message attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 2, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes', $3)
	`, reply, laterReplied, laterJSON(t, laterAuthor))
	intent := laterString(t, db, "the Retry's message intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'message', d.message_id, $2, d.attempt, 'issue:' || $3, $4, 'direct', d.delivery, $5, d.claimed_at, d.created_at
		from message_deliveries d where d.message_id = $1 and d.attempt = 2
		returning id::text
	`, reply, target, relayIssue, laterReplied, model.MessageIdempotencyKey(reply, "steer"))
	laterExec(t, db, "the later release's mirror of the Retry's attempt", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at,
		                                requested_by)
		select message_id, $2, attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1 and attempt = 2
	`, reply, target)
	return intent
}

// seedLaterRetryMirrors writes count replies on T-1 to s-mirrored, each a comment and the message
// of one id with its comment.created, published, and a Retry of this build of each as a message:
// the message side's attempt 1 failed and its attempt 2, the Retry's, pending under a claim that
// lapsed 66 hours ago, inside the duplicate window and before any attempt an older build left in
// the test, and the later release's mirror of both on the comment side, in step. The Retry's
// message intent, first tried 30 hours after it committed, is bounded by its window alone, and
// waits out a back-off three hours out, past every back-off of the later release's intents in the
// test. That intent and the message attempt it names are this build's own rows - no comment
// intent names the attempt (model.LaterReleaseIntentSQL) - whose claim this build's outbox renews
// and whose back-off wakes its intent pass, so the test holds the mirrors' comment side alone to
// the later release's rows. Each mirrored attempt is one the adoption's comment arm would owe but
// for the message intent that names it (model.LaterReleaseCommentAttemptSQL): its comment has an
// issue and a comment.created, and it is its mention's attempt, pending and held by no sender. It
// answers the posts.
func seedLaterRetryMirrors(t *testing.T, db *store.Store, count int) []string {
	t.Helper()
	target := "session:" + laterMirror
	author := laterJSON(t, laterAuthor)
	posts := seedLaterBatchPosts(t, db, count, "s-mirrored, a reply this build retried as a message, ", laterMirror)
	keys := make([]string, len(posts))
	for i, post := range posts {
		keys[i] = model.MessageIdempotencyKey(post, "steer")
	}
	laterExec(t, db, "the mirrored replies' comment.created, published", `
		insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select $2, 3000000 + row_number() over (order by p.id), 'comment.created', $3, jsonb_build_object('id', p.id::text),
		       false, now()
		from unnest($1::uuid[]) p(id)
	`, posts, relayIssue, author)
	laterExec(t, db, "the mirrored replies' message attempts, the Retry's pending", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, claimed_at, created_at,
		                                requested_by)
		select id, 1, 'steer', $2, 'failed', 'not sent: the listener refused it', now() - interval '67 hours',
		       now() - interval '67 hours', $3::jsonb from unnest($1::uuid[]) id
		union all
		select id, 2, 'steer', $2, 'pending', null, now() - interval '66 hours', now() - interval '66 hours', $3::jsonb
		from unnest($1::uuid[]) id
	`, posts, laterMirror, author)
	laterExec(t, db, "the Retries' message intents, backed off", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, attempt_count, next_attempt_at, first_tried_at, last_error,
		                              created_at)
		select 'message', p.id, $3, 2, 'issue:' || $4, $5, 'direct', 'steer', p.key, d.claimed_at, 1,
		       now() + interval '3 hours', d.created_at + interval '30 hours', 'the listener was not up', d.created_at
		from unnest($1::uuid[], $2::text[]) p(id, key)
		join message_deliveries d on d.message_id = p.id and d.attempt = 2
	`, posts, keys, target, relayIssue, laterMirror)
	laterExec(t, db, "the later release's mirror of the attempts", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, claimed_at,
		                                created_at, requested_by)
		select message_id, $2, attempt, delivery, session_id, state, error, claimed_at, created_at, requested_by
		from message_deliveries where message_id = any($1::uuid[])
	`, posts, target)
	return posts
}

// seedLaterNamedMessageAttempts writes count posts the later release carried into comments on
// T-1, to s-named, each a comment and the message of one id with no comment.created: the message's
// attempt 1 and the later release's copy of it on the comment side, pending in step under a claim
// that lapsed 65 hours ago, inside the duplicate window and before any attempt an older build left
// in the test, and the copy's comment intent, first tried a minute after it committed and waiting
// out a back-off. Each message attempt is one the adoption's message arm would owe but for the
// comment intent that names it (model.LaterReleaseMessageAttemptSQL): it is its message's latest,
// pending and held by no sender. It answers the posts.
func seedLaterNamedMessageAttempts(t *testing.T, db *store.Store, count int) []string {
	t.Helper()
	target := "session:" + laterNamed
	posts := seedLaterBatchPosts(t, db, count, "s-named, a message the later release carried, ", laterNamed)
	keys := make([]string, len(posts))
	for i, post := range posts {
		keys[i] = model.CommentMentionIdempotencyKey(post, target, "steer")
	}
	laterExec(t, db, "the carried messages' attempts, pending", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select id, 1, 'steer', $2, 'pending', now() - interval '65 hours', now() - interval '65 hours', $3::jsonb
		from unnest($1::uuid[]) id
	`, posts, laterNamed, laterJSON(t, laterAuthor))
	laterExec(t, db, "the comment side's copies of the attempts, pending", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at,
		                                requested_by)
		select message_id, $2, attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from message_deliveries where message_id = any($1::uuid[])
	`, posts, target)
	laterExec(t, db, "the copies' comment intents, backed off", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, attempt_count, next_attempt_at, first_tried_at, last_error,
		                              created_at)
		select 'comment', p.id, $3, 1, 'issue:' || $4, $5, 'mention', 'steer', p.key, d.claimed_at, 1,
		       now() + interval '1 hour', d.created_at + interval '1 minute', 'the listener was not up', d.created_at
		from unnest($1::uuid[], $2::text[]) p(id, key)
		join comment_deliveries d on d.comment_id = p.id and d.target = $3 and d.attempt = 1
	`, posts, keys, target, relayIssue, laterNamed)
	return posts
}

// laterRole is the role of TestTheOutboxLeavesARelease1PostAlone's kept deliveries, and
// laterOwnedIssue the issue of the later release's carried post to it that has an owner.
const (
	laterRole       = "later-kept"
	laterOwnedIssue = "T-2"
)

// laterRoleDelivery is a post of this build to laterRole and its attempt, queued under the
// envelope of the copy of its delivery that the role's kept lane holds.
type laterRoleDelivery struct {
	post   listenerwire.DispatchPost
	queued roleAttempt
}

// laterRoleExpiries is what seedLaterRoleExpiries wrote: the later release's carried posts to
// laterRole, the post of this build whose expiry notice follows each one's, the end of each of the
// four copies, by its envelope, as the expiry pass records it, and the stream sequence of the last
// notice.
type laterRoleExpiries struct {
	carried []string
	behind  []laterRoleDelivery
	ends    map[string]keptDeliveryExpiryRow
	last    uint64
}

// seedLaterRoleExpiries writes two posts to laterRole that the later release carried from messages
// into comments, each a comment and the message of one id with no comment.created: one on
// laterOwnedIssue, an issue of its own, and one on no issue and no document, as that release keeps
// a message with no issue to a role until an attempt reaches a session. Each has its mention of the
// role and attempt 1 on both sides, queued with no session pinned and no reply under the envelope
// of the copy of its delivery that client keeps on the role's kept lane, which names it as a
// comment; the ownerless post's notice says its forward may have reached a holder. Behind the owned
// post goes a message of this build on T-1 to the role, and behind the ownerless one a comment,
// each with its attempt queued under a copy of its own. client stores the four copies' expiry
// notices, each carried post's just before the one of the post behind it.
func seedLaterRoleExpiries(t *testing.T, db *store.Store, client *bus.Client) laterRoleExpiries {
	t.Helper()
	laterExec(t, db, "issue "+laterOwnedIssue, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'TT', 2, 'The carried post''s issue', '{"kind":"user","id":"alice"}', 'V')
	`, laterOwnedIssue)
	expiries := laterRoleExpiries{ends: map[string]keptDeliveryExpiryRow{}}
	for _, carried := range []struct {
		issue   *string
		forward bool
		behind  keptDeliveryKind
	}{
		{new(laterOwnedIssue), false, keptDeliveryKindOf(t, listenerwire.DispatchPostMessage)},
		{nil, true, keptDeliveryKindOf(t, listenerwire.DispatchPostComment)},
	} {
		post := laterString(t, db, "the carried role post", `
			insert into comments (issue_key, author, body) values ($1, $2, 'A message to the role, carried into comments.')
			returning id::text
		`, carried.issue, laterJSON(t, laterAuthor))
		laterExec(t, db, "the carried role post's message", `
			insert into messages (id, issue_key, author, body, target) select id, issue_key, author, body, $2 from comments where id = $1
		`, post, "role:"+laterRole)
		kept := keepDelivery(t, client, laterRole, listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: post})
		envelope := envelopeOf(t, kept).EventID
		for _, side := range keptDeliveryKinds {
			seedRoleAttempts(t, db, listenerwire.DispatchPost{Kind: side.post, ID: post}, laterRole, roleAttempt{
				attempt: 1, delivery: "aside", session: side.unpinned, envelope: envelope,
				state: model.DeliveryStateQueued, failure: sqlNull,
			})
		}
		expiries.ends[envelope] = keptDeliveryExpiryRow{
			envelope: envelope, role: laterRole, kind: listenerwire.DispatchPostComment, post: post, forward: carried.forward,
		}
		behind := laterRoleDelivery{post: seedRolePost(t, db, carried.behind.post, laterRole)}
		behindCopy := keepDelivery(t, client, laterRole, behind.post)
		behind.queued = roleAttempt{
			attempt: 1, delivery: "aside", session: carried.behind.unpinned, envelope: envelopeOf(t, behindCopy).EventID,
			state: model.DeliveryStateQueued, failure: sqlNull,
		}
		seedRoleAttempts(t, db, behind.post, laterRole, behind.queued)
		expiries.ends[behind.queued.envelope] = keptDeliveryExpiryRow{
			envelope: behind.queued.envelope, role: laterRole, kind: behind.post.Kind, post: behind.post.ID,
		}
		notice := expiryNoticeOf(t, laterRole, kept)
		notice.ForwardUnconfirmed = carried.forward
		if err := client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
			t.Fatalf("store the expiry notice of the carried post's copy: %v", err)
		}
		expire(t, client, laterRole, behindCopy)
		expiries.carried = append(expiries.carried, post)
		expiries.behind = append(expiries.behind, behind)
	}
	expiries.last = lastNotice(t, client, bus.KeptExpiredSubject(laterRole))
	return expiries
}

// keptDeliveryKindOf is the kind of keptDeliveryKinds whose post is post.
func keptDeliveryKindOf(t *testing.T, post string) keptDeliveryKind {
	t.Helper()
	for _, kind := range keptDeliveryKinds {
		if kind.post == post {
			return kind
		}
	}
	t.Fatalf("no kept delivery kind is of post %q", post)
	return keptDeliveryKind{}
}

// seedLaterBatchPosts writes count posts on T-1 to session, each a comment and the message of one
// id, its body prefix and its number, with the comment's mention of session, and answers their
// ids.
func seedLaterBatchPosts(t *testing.T, db *store.Store, count int, prefix, session string) []string {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `
		insert into comments (issue_key, author, body)
		select $1, $2, $3 || n from generate_series(1, $4::int) n
		returning id::text
	`, relayIssue, laterJSON(t, laterAuthor), prefix, count)
	if err != nil {
		t.Fatalf("seed the posts of %s: %v", session, err)
	}
	posts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the posts of %s: %v", session, err)
	}
	laterExec(t, db, "the posts' messages and mentions", `
		with mentioned as (
			insert into comment_mentions (comment_id, target, delivery) select id, $2, 'steer' from unnest($1::uuid[]) id
		)
		insert into messages (id, issue_key, author, body, target)
		select id, issue_key, author, body, $2 from comments where id = any($1::uuid[])
	`, posts, "session:"+session)
	return posts
}

// seedOldBuildMessage writes a message to s-adopted on T-1 as a build before the delivery intents
// left it: the message, its event, published, and attempt 1, pending, opened 60 hours ago under a
// claim that lapsed then, with no intent, which the outbox's first pass adopts. It answers the
// message.
func seedOldBuildMessage(t *testing.T, db *store.Store, rig *relayRig) string {
	t.Helper()
	target := "session:" + laterAdopted
	body := "s-adopted, a message an older build left pending."
	message := laterString(t, db, "the older build's message", `
		insert into messages (issue_key, author, body, target) values ($1, $2, $3, $4) returning id::text
	`, relayIssue, laterJSON(t, laterAuthor), body, target)
	laterExec(t, db, "the older build's attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', now() - interval '60 hours', now() - interval '60 hours', $3)
	`, message, laterAdopted, laterJSON(t, laterAuthor))
	event := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "message.created", Actor: laterAuthor,
		Payload: model.MessageEventPayload{Message: model.Message{
			ID: message, IssueKey: new(relayIssue), Author: laterAuthor, Body: body, Target: &target,
		}},
	})
	laterExec(t, db, "the older build's event, published", `update events set published_at = now() where id = $1`, event.ID)
	return message
}

// laterPostsAtSize brings comments, messages and events up to size rows each with posts on T-1
// that nothing delivers - comments and messages with no mention, no target and no attempt, and the
// comments' comment.created events, published - and analyzes the three tables, so a plan read next
// is the one the planner makes at that size.
func laterPostsAtSize(t *testing.T, db *store.Store, size int) {
	t.Helper()
	author := laterJSON(t, laterAuthor)
	laterExec(t, db, fmt.Sprintf("comments up to %d rows", size), `
		insert into comments (issue_key, author, body)
		select $1, $2, 'A comment the plan is read beside, ' || n
		from generate_series(1, $3::int - (select count(*) from comments)::int) n
	`, relayIssue, author, size)
	laterExec(t, db, fmt.Sprintf("messages up to %d rows", size), `
		insert into messages (issue_key, author, body)
		select $1, $2, 'A message the plan is read beside, ' || n
		from generate_series(1, $3::int - (select count(*) from messages)::int) n
	`, relayIssue, author, size)
	laterExec(t, db, fmt.Sprintf("events up to %d rows", size), `
		insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select $1, 1000000 + (select count(*) from events) + row_number() over (order by c.id), 'comment.created', $2,
		       jsonb_build_object('id', c.id::text), false, now()
		from comments c
		where c.body like 'A comment the plan is read beside, %'
		  and not exists (select 1 from events e where e.type = 'comment.created' and e.payload ->> 'id' = c.id::text)
		limit greatest($3::int - (select count(*) from events)::int, 0)
	`, relayIssue, author, size)
	laterExec(t, db, "the statistics of comments, messages and events", `analyze comments, messages, events`)
}

// laterExec runs one statement of the test's seed.
func laterExec(t *testing.T, db *store.Store, what, statement string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
}

// laterString runs one statement of the test's seed and answers the one text it returns.
func laterString(t *testing.T, db *store.Store, what, statement string, args ...any) string {
	t.Helper()
	var value string
	if err := db.Pool.QueryRow(context.Background(), statement, args...).Scan(&value); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
	return value
}

// laterJSON is value as the JSON a jsonb column takes.
func laterJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %v: %v", value, err)
	}
	return encoded
}

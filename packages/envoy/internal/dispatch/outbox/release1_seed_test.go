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

type laterDirectPost struct {
	post, abandonedPost string
}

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

func seedLaterCarriedMessageOwed(t *testing.T, db *store.Store) string {
	t.Helper()
	post := seedLaterCarriedRows(t, db, "s-moved, a message the later release carried, its attempt owed.", laterMoved)
	laterExec(t, db, "the carried message's owed attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes', $3)
	`, post, laterMoved, laterJSON(t, laterAuthor))
	return post
}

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

func laterCopyAttempts(t *testing.T, db *store.Store, post, target string) {
	t.Helper()
	laterExec(t, db, "the comment side's copies of the message's attempts", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, envelope_id,
		                                claimed_at, created_at, requested_by)
		select message_id, $2, attempt, delivery, session_id, state, error, envelope_id, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1
	`, post, target)
}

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

const (
	laterRole       = "later-kept"
	laterOwnedIssue = "T-2"
)

type laterRoleDelivery struct {
	post   listenerwire.DispatchPost
	queued roleAttempt
}

type laterRoleExpiries struct {
	carried []string
	behind  []laterRoleDelivery
	ends    map[string]keptDeliveryExpiryRow
	last    uint64
}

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
	laterExec(t, db, "the statistics of the posts and their delivery rows",
		`analyze comments, messages, events, comment_deliveries, message_deliveries, delivery_intents`)
}

func laterExec(t *testing.T, db *store.Store, what, statement string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
}

func laterString(t *testing.T, db *store.Store, what, statement string, args ...any) string {
	t.Helper()
	var value string
	if err := db.Pool.QueryRow(context.Background(), statement, args...).Scan(&value); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
	return value
}

func laterJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %v: %v", value, err)
	}
	return encoded
}

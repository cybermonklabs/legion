package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testnatsstream"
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
	laterExec(t, db, "the direct post's attempt and its Retry's, each with a free claim", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		values ($1, $2, 1, 'steer', $3, 'pending', null, now() - interval '30 hours'),
		       ($1, $2, 2, 'steer', $3, 'pending', null, now() - interval '10 minutes')
	`, post, target, laterDirect)
	var event int64
	if err := db.Pool.QueryRow(context.Background(), `
		with written as (
			insert into events (seq, type, actor, payload, notify)
			values (0, 'comment.created', $1, jsonb_build_object('id', $2::text, 'mentions', jsonb_build_array(
				jsonb_build_object('target', $3::text, 'delivery', 'steer'))), true)
			returning id
		), delivered as (
			insert into event_delivery_state (id, published_at) select id, now() from written
		)
		select id from written
	`, author, post, target).Scan(&event); err != nil {
		t.Fatalf("seed the direct post's event: %v", err)
	}
	laterExec(t, db, "the direct post's two intents: the first's committed 30 hours ago and tried in its first minute, "+
		"the Retry's backed off", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, addressee, reason,
		                              delivery, dedupe_id, claimed_at, attempt_count, next_attempt_at, first_tried_at,
		                              last_error, created_at)
		select 'comment', $1, $2, d.attempt, case when d.attempt = 1 then $3::bigint end, 'agent:' || $4, $4, 'mention',
		       'steer', $5, d.claimed_at, 1, now() + interval '1 hour', d.created_at + interval '1 minute',
		       'the listener was not up', d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2
	`, post, target, event, laterDirect, model.CommentMentionIdempotencyKey(post, target, "steer", 1))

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
	laterExec(t, db, "the retried direct post's comment.created", `
		with written as (
			insert into events (seq, type, actor, payload, notify)
			values (0, 'comment.created', $1, jsonb_build_object('id', $2::text, 'mentions', jsonb_build_array(
				jsonb_build_object('target', $3::text, 'delivery', 'steer'))), true)
			returning id
		)
		insert into event_delivery_state (id, published_at) select id, now() from written
	`, author, abandoned, target)
	laterExec(t, db, "the retried direct post's intent, due", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', $1, $2, 2, 'agent:' || $3, $3, 'mention', 'steer', $4, d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 2
	`, abandoned, target, laterDirect, model.CommentMentionIdempotencyKey(abandoned, target, "steer", 2))
	return laterDirectPost{post: post, abandonedPost: abandoned}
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
	`, post, target, relayIssue, laterCarried, model.MessageIdempotencyKey(post, "steer"))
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
	`, post, target, relayIssue, laterCarried, model.MessageIdempotencyKey(post, "steer"))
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
	key := model.MessageIdempotencyKey(post, "steer")
	laterExec(t, db, "the carried direct message's new attempt's comment intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		select 'comment', $1, $2, 2, 'agent:' || $3, $3, 'mention', 'steer', $4, d.claimed_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 2
	`, post, target, session, key)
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
	if len(committed) != 1 || committed[0].PostKind != kind || committed[0].Reason != reason || committed[0].Attempt != 2 ||
		committed[0].EventOwner != "agent:"+session || committed[0].State != model.IntentPending || committed[0].DedupeID != key {
		t.Fatalf("%s committed the intents %+v, want one %s intent of attempt 2 on agent:%s, pending under %s",
			what, committed, kind, session, key)
	}
	claim := laterClaimAttempt(t, db.Pool, "the Retry's claim, aged past the claims' renewal, on the message side and as the "+
		"mirror copies it", post, 2, laterAgedClaim, target)
	laterClaimIntent(t, db, "that claim on the Retry's intent", committed[0].ID, claim)
	return post
}

func seedLaterThreadReply(t *testing.T, db *store.Store, rig *relayRig, thread, session, body string) string {
	t.Helper()
	target := "session:" + session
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
			Mentions: []model.Mention{{Target: target, Delivery: "steer", SessionID: new(session)}},
		}},
	})
	laterExec(t, db, "the reply's comment.created, published", `update event_delivery_state set published_at = now() where id = $1`, created.ID)
	laterExec(t, db, "the reply's attempts as messages, a Retry's pending", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'failed', 'not sent: the listener refused it', now() - interval '30 minutes',
		        now() - interval '30 minutes', $3),
		       ($1, 2, 'steer', $2, 'pending', null, now() - interval '20 minutes', now() - interval '20 minutes', $3)
	`, post, session, laterJSON(t, laterAuthor))
	return post
}

const laterBothDue = ""

func seedLaterRetriedByBoth(t *testing.T, db *store.Store, rig *relayRig, thread, session, body, backedOff string) string {
	t.Helper()
	target := "session:" + session
	post := seedLaterThreadReply(t, db, rig, thread, session, body)
	laterExec(t, db, "this build's Retry's message intent of attempt 2", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'message', d.message_id, $2, d.attempt, 'issue:' || $3, $4, 'direct', d.delivery, $5, d.claimed_at, d.created_at
		from message_deliveries d where d.message_id = $1 and d.attempt = 2
	`, post, target, relayIssue, session, model.MessageIdempotencyKey(post, "steer"))
	laterCopyAttempts(t, db, post, target)
	claim := laterClaimAttempt(t, db.Pool, "the later release's comment Retry of the mirrored attempt 2: its claim, aged past "+
		"the claims' renewal, on both sides", post, 2, laterAgedClaim, target)
	laterExec(t, db, "that comment Retry's comment intent of attempt 2, under its claim", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		values ('comment', $1, $2, 2, 'issue:' || $3, $4, 'mention', 'steer', $5, $6)
	`, post, target, relayIssue, session, model.MessageIdempotencyKey(post, "steer"), claim)
	if backedOff != laterBothDue {
		laterExec(t, db, "the "+backedOff+" intent of attempt 2, backed off", `
			update delivery_intents
			set attempt_count = 1, next_attempt_at = now() + interval '1 hour', first_tried_at = created_at,
			    last_error = 'the listener was not up'
			where post_kind = $2 and post_id = $1 and attempt = 2
		`, post, backedOff)
	}
	return post
}

func seedLaterCarriedMessageOwed(t *testing.T, db *store.Store) string {
	t.Helper()
	post := seedLaterCarriedRows(t, db, "s-moved, a message the later release carried, its attempt owed.", laterMoved)
	laterExec(t, db, "the carried message's owed attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes', $3)
	`, post, laterMoved, laterJSON(t, laterAuthor))
	laterCopyAttempts(t, db, post, "session:"+laterMoved)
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
	`, post, target, edit.ID, relayIssue, edit.Seq, laterEdited, model.MessageIdempotencyKey(post, "steer"))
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
	key := model.MessageIdempotencyKey(reply, "steer")
	laterExec(t, db, "the reply's intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, dedupe_id, claimed_at)
		select 'comment', $1, $2, 1, $3, 'issue:' || $4, $5, $6, 'mention', 'steer', $7, d.claimed_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, reply, target, event.ID, relayIssue, event.Seq, laterReplied, key)
	return reply, key
}

func seedLaterPairedReply(t *testing.T, db *store.Store, rig *relayRig, thread, session string, opened time.Duration) (string, int64) {
	t.Helper()
	target := "session:" + session
	body := session + ", a reply in the carried thread whose intents both builds wrote."
	reply := seedComment(t, db, relayIssue, laterAuthor, body, &thread)
	laterExec(t, db, "the reply's message and its mention", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer'))
		insert into messages (id, issue_key, author, body, target, in_reply_to)
		select id, issue_key, author, body, $2, $3 from comments where id = $1
	`, reply, target, thread)
	laterExec(t, db, "the reply's attempt 1 on the message side, opened "+opened.String()+" ago, its claim lapsed", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', now() - make_interval(secs => $3), now() - make_interval(secs => $3), $4)
	`, reply, session, opened.Seconds(), laterJSON(t, laterAuthor))
	laterCopyAttempts(t, db, reply, target)
	event := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: laterAuthor,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: reply, IssueKey: new(relayIssue), Author: laterAuthor, Body: body, ReplyTo: &thread,
			Mentions: []model.Mention{{Target: target, Delivery: "steer", SessionID: new(session)}},
		}},
	})
	laterExec(t, db, "the later release's comment intent of attempt 1 on the reply's event, and the message intent a "+
		"Retry of this build in steer committed over that attempt once its claim lapsed", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, dedupe_id, claimed_at, created_at)
		select 'comment', d.comment_id, d.target, d.attempt, $2::bigint, 'issue:' || $3, $4::bigint, $5, 'mention', d.delivery, $6,
		       d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.attempt = 1
		union all
		select 'message', m.message_id, $7, m.attempt, null::bigint, 'issue:' || $3, null::bigint, $5, 'direct', m.delivery, $6,
		       m.claimed_at, m.created_at
		from message_deliveries m where m.message_id = $1 and m.attempt = 1
	`, reply, event.ID, relayIssue, event.Seq, session, model.MessageIdempotencyKey(reply, "steer"), target)
	return reply, event.ID
}

func seedLaterPairedAnswer(t *testing.T, db *store.Store, rig *relayRig, thread, session string) (string, int64) {
	t.Helper()
	post, event := seedLaterPairedReply(t, db, rig, thread, session, 10*time.Minute)
	laterExec(t, db, "the reply's event as the later release's answer route writes it, with no comment.created", `
		update events set type = 'comment.answered', actor = $2, payload = jsonb_set(payload, '{author}', $2) where id = $1
	`, event, laterJSON(t, model.Actor{Kind: "session", ID: laterReplied}))
	return post, event
}

func seedLaterMirroredPair(t *testing.T, db *store.Store, rig *relayRig, thread, session string) (string, int64) {
	t.Helper()
	post := seedLaterRetriedByBoth(t, db, rig, thread, session,
		session+", a reply in the carried thread whose mirrored attempt 2 both builds retried.", laterBothDue)
	event := eventOfPost(t, db, "comment.created", post)
	laterExec(t, db, "the reply's comment.created, which names no intent, still to be published",
		`update event_delivery_state set published_at = null where id = $1`, event)
	return post, event
}

func seedLaterRetriedOverItsMirror(t *testing.T, db *store.Store, rig *relayRig, thread, session string) (string, int64) {
	t.Helper()
	target := "session:" + session
	post := seedLaterThreadReply(t, db, rig, thread, session,
		session+", a reply whose mirrored attempt 2 a comment Retry of an older build took.")
	event := eventOfPost(t, db, "comment.created", post)
	laterExec(t, db, "the reply's comment.created, still to be published",
		`update event_delivery_state set published_at = null where id = $1`, event)
	laterExec(t, db, "this build's message Retry's intent of attempt 2", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'message', d.message_id, $2, d.attempt, 'issue:' || $3, $4, 'direct', d.delivery, $5, d.claimed_at, d.created_at
		from message_deliveries d where d.message_id = $1 and d.attempt = 2
	`, post, target, relayIssue, session, model.MessageIdempotencyKey(post, "steer"))
	laterCopyAttempts(t, db, post, target)
	laterExec(t, db, "the intent an older build's comment Retry committed over the mirror of attempt 2, on the reply's event", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, dedupe_id, claimed_at)
		select 'comment', d.comment_id, d.target, d.attempt, e.id, 'issue:' || $3, e.seq, $4, 'mention', d.delivery, $5, now()
		from comment_deliveries d join events e on e.id = $2
		where d.comment_id = $1 and d.target = $6 and d.attempt = 2
	`, post, event, relayIssue, session, model.CommentMentionIdempotencyKey(post, target, "steer", 1), target)
	return post, event
}

func seedLaterHeldBehindAPair(t *testing.T, db *store.Store, rig *relayRig, thread, session string) (string, int64) {
	t.Helper()
	target := "session:" + session
	body := session + ", a reply whose own intent waits behind a newer pair of its key."
	reply := seedComment(t, db, relayIssue, laterAuthor, body, &thread)
	laterExec(t, db, "the reply's message, its mention and its attempt 1", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')),
		attempted as (
			insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, created_at)
			values ($1, $2, 1, 'steer', 'pending', now() - interval '30 minutes', now() - interval '30 minutes')
		)
		insert into messages (id, issue_key, author, body, target, in_reply_to)
		select id, issue_key, author, body, $2, $3 from comments where id = $1
	`, reply, target, thread)
	event := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: laterAuthor,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: reply, IssueKey: new(relayIssue), Author: laterAuthor, Body: body, ReplyTo: &thread,
			Mentions: []model.Mention{{Target: target, Delivery: "steer", SessionID: new(session)}},
		}},
	})
	key := model.MessageIdempotencyKey(reply, "steer")
	laterExec(t, db, "the reply's intent of attempt 1 on its event", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, dedupe_id, claimed_at, created_at)
		select 'comment', $1, $2, 1, $3, 'issue:' || $4, $5, $6, 'mention', 'steer', $7, d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, reply, target, event.ID, relayIssue, event.Seq, session, key)
	laterExec(t, db, "the reply's attempts on the message side: the mirror of attempt 1 and this build's Retry, attempt 2", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', now() - interval '30 minutes', now() - interval '30 minutes', $3),
		       ($1, 2, 'steer', $2, 'pending', now() - interval '20 minutes', now() - interval '20 minutes', $3)
	`, reply, session, laterJSON(t, laterAuthor))
	laterExec(t, db, "this build's message Retry's intent of attempt 2, the later release's mirror of that attempt and "+
		"its comment intent of the reply's key", `
		with retried as (
			insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
			                              dedupe_id, claimed_at, created_at)
			values ('message', $1, $2, 2, 'issue:' || $3, $4, 'direct', 'steer', $5,
			        now() - interval '20 minutes', now() - interval '20 minutes')
		),
		mirrored as (
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
			values ($1, $2, 2, 'steer', $4, 'pending', now() - interval '20 minutes', now() - interval '20 minutes')
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		values ('comment', $1, $2, 2, 'issue:' || $3, $4, 'mention', 'steer', $5,
		        now() - interval '20 minutes', now() - interval '20 minutes')
	`, reply, target, relayIssue, session, key)
	return reply, event.ID
}

func seedLaterHeldBehindAPairPastAFailure(t *testing.T, db *store.Store, rig *relayRig, thread, session string) (string, int64) {
	t.Helper()
	post, event := seedLaterHeldBehindAPair(t, db, rig, thread, session)
	for table, id := range map[string]string{
		"comment_deliveries": "comment_id", "message_deliveries": "message_id", "delivery_intents": "post_id",
	} {
		laterExec(t, db, "room for an attempt before those of "+table, `update `+table+` set attempt = attempt + 10 where `+id+` = $1`, post)
		laterExec(t, db, "the attempts of "+table+", each one later", `update `+table+` set attempt = attempt - 9 where `+id+` = $1`, post)
	}
	laterExec(t, db, "the reply's failed attempt 1", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, created_at)
		values ($1, 'session:' || $2::text, 1, 'steer', $2, 'failed', 'the listener gave no answer', now() - interval '40 minutes')
	`, post, session)
	return post, event
}

func seedLaterRoleEdit(t *testing.T, db *store.Store, rig *relayRig, post, role string) (string, int64) {
	t.Helper()
	return seedLaterRoleEditBy(t, db, rig, post, role, laterAuthor)
}

func seedLaterRoleEditBy(t *testing.T, db *store.Store, rig *relayRig, post, role string, author model.Actor) (string, int64) {
	t.Helper()
	target := "role:" + role
	laterExec(t, db, "the edit's mention of "+target+" and its attempt, naming no session", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery, added_at) values ($1, $2, 'steer', now()))
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, created_at)
		values ($1, $2, 1, 'steer', 'pending', now() - interval '10 minutes', now() - interval '10 minutes')
	`, post, target)
	edit := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.edited", Actor: author,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: post, IssueKey: new(relayIssue), Author: author, Body: "@" + role + ", a carried message edited to mention a role.",
			Mentions: []model.Mention{{Target: target, Delivery: "steer"}},
		}},
	})
	laterExec(t, db, "the edit's intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, dedupe_id, claimed_at, created_at)
		values ('comment', $1, $2, 1, $3, 'issue:' || $4, $5, $6, 'mention', 'steer', $7,
		        now() - interval '10 minutes', now() - interval '10 minutes')
	`, post, target, edit.ID, relayIssue, edit.Seq, role, model.MessageIdempotencyKey(post, "steer"))
	return post, edit.ID
}

func seedLaterRolePair(t *testing.T, db *store.Store, rig *relayRig, thread, role string) (string, int64) {
	t.Helper()
	target := "role:" + role
	body := "@" + role + ", a reply in the carried thread whose attempt both builds' intents name."
	reply := seedComment(t, db, relayIssue, laterAuthor, body, &thread)
	laterExec(t, db, "the reply's message, its mention and its attempt 1 on the comment side, naming no session", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')),
		attempted as (
			insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, created_at)
			values ($1, $2, 1, 'steer', 'pending', now() - interval '10 minutes', now() - interval '10 minutes')
		)
		insert into messages (id, issue_key, author, body, target, in_reply_to)
		select id, issue_key, author, body, $2, $3 from comments where id = $1
	`, reply, target, thread)
	laterExec(t, db, "the reply's attempt 1 on the message side, naming no session", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', '', 'pending', now() - interval '10 minutes', now() - interval '10 minutes', $2)
	`, reply, laterJSON(t, laterAuthor))
	event := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: laterAuthor,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: reply, IssueKey: new(relayIssue), Author: laterAuthor, Body: body, ReplyTo: &thread,
			Mentions: []model.Mention{{Target: target, Delivery: "steer"}},
		}},
	})
	laterExec(t, db, "the later release's comment intent of attempt 1 and this build's message intent over it, neither on the event", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		values ('comment', $1, $2, 1, 'issue:' || $3, $4, 'mention', 'steer', $5,
		        now() - interval '10 minutes', now() - interval '10 minutes'),
		       ('message', $1, $2, 1, 'issue:' || $3, $4, 'direct', 'steer', $5,
		        now() - interval '10 minutes', now() - interval '10 minutes')
	`, reply, target, relayIssue, role, model.MessageIdempotencyKey(reply, "steer"))
	return reply, event.ID
}

func retryLaterReplyInOrder(t *testing.T, db *store.Store, rig *relayRig, reply string) string {
	t.Helper()
	target := "session:" + laterReplied
	laterExec(t, db, "the later release's mirror of the reply's attempt 1 on the message side, as it was sent", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, envelope_id, claimed_at,
		                                created_at, requested_by)
		select comment_id, attempt, delivery, coalesce(session_id, ''), state, error, envelope_id, claimed_at, created_at,
		       requested_by
		from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1
	`, reply, target)
	what := "the Retry of this build in aside of the reply"
	if attempt := createdAttempt(t, what, dispatchAs(t, rig.handler, http.MethodPost,
		"/api/v1/messages/"+reply+"/deliveries", map[string]any{"delivery": "aside"})); attempt != 2 {
		t.Fatalf("%s answered attempt %d, want 2: an attempt of its own beside the sent one", what, attempt)
	}
	var retry *model.DeliveryIntent
	for _, intent := range intentsOfPost(t, db, reply) {
		if intent.PostKind == model.IntentPostMessage && intent.Attempt == 2 && intent.State == model.IntentPending &&
			intent.DedupeID == model.MessageIdempotencyKey(reply, "aside") {
			retry = &intent
		}
	}
	if retry == nil {
		t.Fatalf("%s committed the intents %+v, want a pending message intent of attempt 2 under %s", what,
			intentsOfPost(t, db, reply), model.MessageIdempotencyKey(reply, "aside"))
	}
	laterExec(t, db, "the later release's mirror of attempt 2 on the comment side, in step", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at,
		                                requested_by)
		select message_id, $2, attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1 and attempt = 2
	`, reply, target)
	claim := laterClaimAttempt(t, db.Pool, "the lapse of both claims of attempt 2 and of its opening", reply, 2,
		10*time.Minute, target)
	laterClaimIntent(t, db, "the lapse of its intent's claim with them", retry.ID, claim)
	requireLaterInStep(t, db, "the reply's attempt 2", reply, target, 2, retry.ID)
	return retry.ID
}

func laterClaimAttempt(t *testing.T, q store.Queryer, what, post string, attempt int, ago time.Duration, mirroredTo ...string) time.Time {
	t.Helper()
	var claimed time.Time
	if err := q.QueryRow(context.Background(), `
		with claim as (select now() - make_interval(secs => $3) as at),
		message_side as (
			update message_deliveries
			set claimed_at = (select at from claim), created_at = least(created_at, (select at from claim))
			where message_id = $1 and attempt = $2
		),
		comment_side as (
			update comment_deliveries
			set claimed_at = (select at from claim), created_at = least(created_at, (select at from claim))
			where comment_id = $1 and attempt = $2 and target = any($4::text[])
		)
		select at from claim
	`, post, attempt, ago.Seconds(), mirroredTo).Scan(&claimed); err != nil {
		t.Fatalf("write %s: %v", what, err)
	}
	return claimed
}

func laterClaimIntent(t *testing.T, db *store.Store, what, intent string, claim time.Time) {
	t.Helper()
	laterExec(t, db, what, `update delivery_intents set claimed_at = $2 where id = $1`, intent, claim)
}

func requireLaterInStep(t *testing.T, db *store.Store, what, post, target string, attempt int, intent string) {
	t.Helper()
	var inStep, lapsed bool
	if err := db.Pool.QueryRow(context.Background(), `
		select (m.state, m.claimed_at, m.created_at, m.delivery, m.session_id)
		         is not distinct from (c.state, c.claimed_at, c.created_at, c.delivery, c.session_id),
		       m.claimed_at < now() - `+model.DeliveryClaimLapseInterval+`
		         and m.created_at < now() - `+model.DeliveryClaimLapseInterval+` and i.claimed_at = m.claimed_at
		from message_deliveries m
		join comment_deliveries c on c.comment_id = m.message_id and c.target = $2 and c.attempt = m.attempt
		join delivery_intents i on i.id = $4
		where m.message_id = $1 and m.attempt = $3
	`, post, target, attempt, intent).Scan(&inStep, &lapsed); err != nil {
		t.Fatalf("read %s on both sides: %v", what, err)
	}
	if !inStep || !lapsed {
		t.Errorf("%s reads in step on both sides %t, and opened and claimed past the claims' lapse under the claim of "+
			"the intent %s %t, want both", what, inStep, intent, lapsed)
	}
}

func seedLaterCommentRetryOfAMirror(t *testing.T, db *store.Store, rig *relayRig) string {
	t.Helper()
	target := "session:" + laterRaced
	author := laterJSON(t, laterAuthor)
	body := "s-raced, a message of this build the later release mirrored into comments and retried there."
	post := laterString(t, db, "the message of this build", `
		insert into messages (issue_key, author, body, target) values ($1, $2, $3, $4) returning id::text
	`, relayIssue, author, body, target)
	laterExec(t, db, "the message's attempt, sent", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, claimed_at, created_at,
		                                requested_by)
		values ($1, 1, 'steer', $2, 'sent', 'envelope-raced', now() - interval '20 minutes', now() - interval '20 minutes', $3)
	`, post, laterRaced, author)
	laterExec(t, db, "the later release's mirror of the message as a comment", `
		insert into comments (id, issue_key, author, body) select id, issue_key, author, body from messages where id = $1
	`, post)
	laterExec(t, db, "the mirrored comment's mention", `
		insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
	`, post, target)
	created := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: laterAuthor,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: post, IssueKey: new(relayIssue), Author: laterAuthor, Body: body,
			Mentions: []model.Mention{{Target: target, Delivery: "steer", SessionID: new(laterRaced)}},
		}},
	})
	laterExec(t, db, "the mirror's comment.created, published", `update event_delivery_state set published_at = now() where id = $1`, created.ID)
	laterCopyAttempts(t, db, post, target)
	laterExec(t, db, "the later release's comment Retry in aside: its attempt, its claim lapsed, and its comment intent", `
		with attempt as (
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at,
			                                requested_by)
			values ($1, $2, 2, 'aside', $3, 'pending', now() - interval '4 minutes', now() - interval '4 minutes', $4)
			returning claimed_at, created_at
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', $1, $2, 2, 'issue:' || $5, $3, 'mention', 'aside', $6, claimed_at, created_at from attempt
	`, post, target, laterRaced, author, relayIssue, model.MessageIdempotencyKey(post, "aside"))
	laterExec(t, db, "the later release's mirror of that attempt on the message side", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select comment_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from comment_deliveries where comment_id = $1 and attempt = 2
	`, post)
	return post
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
		with written as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select $2, 3000000 + row_number() over (order by p.id), 'comment.created', $3, jsonb_build_object('id', p.id::text),
			       false
			from unnest($1::uuid[]) p(id)
			returning id
		)
		insert into event_delivery_state (id, published_at) select id, now() from written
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
		keys[i] = model.MessageIdempotencyKey(post, "steer")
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

func seedLaterRoleExpiries(t *testing.T, db *store.Store, client *envoybustest.Client) laterRoleExpiries {
	t.Helper()
	laterExec(t, db, "issue "+laterOwnedIssue, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'TT', 2, 'The carried post''s issue', '{"kind":"user","id":"alice"}', 'V')
	`, laterOwnedIssue)
	rig := &roleRig{client: client}
	expiries := laterRoleExpiries{ends: map[string]keptDeliveryExpiryRow{}}
	var behindCopies []envoybustest.StoredMessage
	for _, carried := range []struct {
		issue   *string
		forward bool
		behind  keptDeliveryKind
	}{
		{nil, true, keptDeliveryKindOf(t, listenerwire.DispatchPostComment)},
		{new(laterOwnedIssue), false, keptDeliveryKindOf(t, listenerwire.DispatchPostMessage)},
	} {
		post := laterString(t, db, "the carried role post", `
			insert into comments (issue_key, author, body) values ($1, $2, 'A message to the role, carried into comments.')
			returning id::text
		`, carried.issue, laterJSON(t, laterAuthor))
		laterExec(t, db, "the carried role post's message", `
			insert into messages (id, issue_key, author, body, target) select id, issue_key, author, body, $2 from comments where id = $1
		`, post, "role:"+laterRole)
		laterExec(t, db, "the carried role post's mention", `
			insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'aside')
		`, post, "role:"+laterRole)
		kept := keepDelivery(t, rig, laterRole, listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: post})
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
		behindCopy := keepDelivery(t, rig, laterRole, behind.post)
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
		expiries.carried = append(expiries.carried, post)
		expiries.behind = append(expiries.behind, behind)
		behindCopies = append(behindCopies, behindCopy)
	}
	for _, behindCopy := range behindCopies {
		expire(t, client, laterRole, behindCopy)
	}
	expiries.last = lastNotice(t, rig, bus.KeptNoticeExpiredSubject(laterRole))
	return expiries
}

func streamClient(t *testing.T) (string, *envoybustest.Client) {
	t.Helper()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	if err := envoybustest.ProvisionKeptNotices(client.JS(), 1); err != nil {
		t.Fatalf("provision the kept-notices stream: %v", err)
	}
	return url, client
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
	laterExec(t, db, "the older build's event, published", `update event_delivery_state set published_at = now() where id = $1`, event.ID)
	return message
}

func laterPostsAtSize(t *testing.T, db *store.Store, size int) {
	t.Helper()
	author := laterJSON(t, laterAuthor)
	ctx := context.Background()
	err := storetest.WithoutStatementTimeout(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('session_replication_role', 'replica', true)`); err != nil {
			return fmt.Errorf("turn the triggers off: %w", err)
		}
		alwaysTriggers := []struct{ table, trigger string }{
			{"comments", "comments_watermark"},
			{"comments", "comments_scope_marks"},
			{"messages", "messages_scope_marks"},
		}
		for _, row := range alwaysTriggers {
			if _, err := tx.Exec(ctx, `alter table `+row.table+` disable trigger `+row.trigger); err != nil {
				return fmt.Errorf("disable %s: %w", row.trigger, err)
			}
		}
		for _, insert := range []struct{ rows, statement string }{
			{"comments", `
				insert into comments (issue_key, author, body)
				select $1, $2, 'A comment the plan is read beside, ' || n
				from generate_series(1, $3::int - (select count(*) from comments)::int) n`},
			{"messages", `
				insert into messages (issue_key, author, body)
				select $1, $2, 'A message the plan is read beside, ' || n
				from generate_series(1, $3::int - (select count(*) from messages)::int) n`},
			{"events", `
				with written as (
					insert into events (issue_key, seq, type, actor, payload, notify)
					select $1, 1000000 + (select count(*) from events) + row_number() over (order by c.id), 'comment.created', $2,
					       jsonb_build_object('id', c.id::text), false
					from comments c
					where c.body like 'A comment the plan is read beside, %'
					  and not exists (select 1 from events e where e.type = 'comment.created' and e.payload ->> 'id' = c.id::text)
					limit greatest($3::int - (select count(*) from events)::int, 0)
					returning id
				)
				insert into event_delivery_state (id, published_at) select id, now() from written`},
		} {
			if _, err := tx.Exec(ctx, insert.statement, relayIssue, author, size); err != nil {
				return fmt.Errorf("%s: %w", insert.rows, err)
			}
		}
		for _, row := range alwaysTriggers {
			if _, err := tx.Exec(ctx, `alter table `+row.table+` enable always trigger `+row.trigger); err != nil {
				return fmt.Errorf("enable always %s: %w", row.trigger, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed the posts up to %d rows: %v", size, err)
	}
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

package store_test

import (
	"context"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

type messageBridge struct {
	*testing.T
	database *store.Store
}

const bridgeIssue = "BRIDGE-1"

func newMessageBridge(t *testing.T) *messageBridge {
	t.Helper()
	b := &messageBridge{T: t, database: store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())}
	b.exec(queryOne[string](t, context.Background(), b.database, "the search_path of each function", `
		select string_agg(format('alter routine %s set search_path = %s', p.oid::regprocedure,
			case when p.proname = any($1) then quote_literal('') else 'public' end), ';')
		from pg_proc p join pg_language l on l.oid = p.prolang
		where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p') and l.lanname in ('plpgsql', 'sql')
		  and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')`,
		functionsOfThisRelease(t)))
	b.exec(`insert into projects (key, name, default_assignee) values ('BRIDGE', 'The bridge', 'alice')`)
	b.exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ('BRIDGE-1', 'BRIDGE', 1, 'The bridge', '{"kind":"user","id":"alice"}', 'U0001')`)
	return b
}

var madeFunction = regexp.MustCompile(`(?m)^create (?:or replace )?function (\w+)\(`)

func functionsOfThisRelease(t *testing.T) []string {
	t.Helper()
	files, err := fs.Glob(store.Migrations(), "migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, file := range files {
		digits, _, _ := strings.Cut(strings.TrimPrefix(file, "migrations/"), "_")
		if version, err := strconv.Atoi(digits); err != nil || version <= storetest.MovedPostsBaseMigration {
			continue
		}
		text, err := fs.ReadFile(store.Migrations(), file)
		if err != nil {
			t.Fatal(err)
		}
		for _, made := range madeFunction.FindAllStringSubmatch(string(text), -1) {
			names = append(names, made[1])
		}
	}
	if !slices.Contains(names, "message_comments_make") {
		t.Fatalf("the functions this release's migrations make are %q, want the bridge's among them", names)
	}
	return names
}

func (b *messageBridge) exec(statement string, args ...any) {
	b.Helper()
	if _, err := b.database.Pool.Exec(context.Background(), statement, args...); err != nil {
		b.Fatalf("%s: %v", statement, err)
	}
}

func (b *messageBridge) message(issue, target any, body, to string) string {
	b.Helper()
	id := uuid.NewString()
	author, parent := `{"kind":"user","id":"alice"}`, any(nil)
	if to != "" {
		author, parent = `{"kind":"session","id":"s1"}`, to
	}
	b.exec(`insert into messages (id, issue_key, author, body, target, in_reply_to) values ($1, $2, $3, $4, $5, $6)`,
		id, issue, author, body, target, parent)
	return id
}

func (b *messageBridge) attempt(message string, attempt int, session, state string) {
	b.Helper()
	b.exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, $2, 'steer', $3, $4)`,
		message, attempt, session, state)
}

func (b *messageBridge) want(what, want, sql string, args ...any) {
	b.Helper()
	if got := queryOne[string](b.T, context.Background(), b.database, what, `select coalesce((`+sql+`)::text, 'null')`, args...); got != want {
		b.Errorf("%s: %q, want %q", what, got, want)
	}
}

const (
	commentBody     = `select body from comments where id = $1`
	messageBody     = `select body from messages where id = $1`
	commentAttempts = `select string_agg(target || ' ' || attempt || ' ' || state || coalesce(' ' || accepted_as, '') || case when withdrawn_at is null then '' else ' withdrawn' end, ', ' order by target, attempt)
		from comment_deliveries where comment_id = $1`
	messageAttempts = `select string_agg(attempt || ' ' || state || coalesce(' ' || accepted_as, '') || case when withdrawn_at is null then '' else ' withdrawn' end, ', ' order by attempt)
		from message_deliveries where message_id = $1`
)

// If this test fails because it is brittle, delete it.
func TestAMessageOfTheReleaseBeforeIsACommentAtOnce(t *testing.T) {
	t.Parallel()
	b := newMessageBridge(t)
	root := b.message(bridgeIssue, "session:s1", "A question.", "")
	b.attempt(root, 1, "s1", "sent")
	reply := b.message(bridgeIssue, nil, "An answer.", root)
	b.want("the comment", "A question.", commentBody, root)
	b.want("its mention", "session:s1 steer", `select target || ' ' || delivery from comment_mentions where comment_id = $1`, root)
	b.want("its attempt", "session:s1 1 sent", commentAttempts, root)
	b.want("the answer's thread", root, `select reply_to from comments where id = $1 and answers = reply_to`, reply)
	b.want("the index the comment owes", "true", `select owed_at is not null and windows_owed_at is not null from comment_block_state where comment_id = $1`, root)
}

// TestACarriedAnswerWithNoDeliveryKeepsItsTarget checks the copied and live older-build
// answers without adding mentions or deliveries, and leaves ordinary posts without an answer target.
func TestACarriedAnswerWithNoDeliveryKeepsItsTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := &messageBridge{T: t, database: store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)}
	b.exec(`insert into projects (key, name, default_assignee) values ('BRIDGE', 'The bridge', 'alice')`)
	b.exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ('BRIDGE-1', 'BRIDGE', 1, 'The bridge', '{"kind":"user","id":"alice"}', 'U0001')`)
	root := b.message(bridgeIssue, "session:s1", "A question.", "")
	answer := b.message(bridgeIssue, "session:s1", "The carried answer.", root)
	person := uuid.NewString()
	b.exec(`insert into messages (id, issue_key, author, body, target, in_reply_to)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'A targeted reply.', 'session:s1', $3)`, person, bridgeIssue, root)
	if err := b.database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	storetest.CopyMovedPosts(t, b.database)
	b.want("the carried answer's target", "session:s1", `select answer_target from comments where id = $1`, answer)
	b.want("the ordinary message's answer target", "null", `select answer_target from comments where id = $1`, root)
	b.want("the person's reply's answer target", "null", `select answer_target from comments where id = $1`, person)
	live := b.message(bridgeIssue, "session:s1", "The older build's live answer.", root)
	b.want("the live answer's target", "session:s1", `select answer_target from comments where id = $1`, live)
	for _, id := range []string{answer, live} {
		b.want("the answer's mention and delivery count", "0", `
			select (select count(*) from comment_mentions where comment_id = $1)
			     + (select count(*) from comment_deliveries where comment_id = $1)`, id)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnEditOfTheReleaseBeforeKeepsTheTextItReplaces(t *testing.T) {
	t.Parallel()
	b := newMessageBridge(t)
	id := b.message(bridgeIssue, "session:s1", "First.", "")
	b.exec(`update comments set body = 'Edited in this release.', edited_at = now() where id = $1`, id)
	b.want("the message after this release's edit", "First.", messageBody, id)
	b.exec(`insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at, changed_at)
		values ($1::uuid, 'b1', 'message/' || $1::text || '#b1', 0, 'paragraph', 'x', 'First.', now(), now(), now())`, id)
	b.want("the blocks the older index put on the comment", "0", `select count(*) from comment_blocks where comment_id = $1`, id)
	b.exec(`insert into post_body_history (message_id, body, edited_by) values ($1, 'First.', '{"kind":"user","id":"alice"}')`, id)
	b.exec(`update messages set body = 'Edited in the release before.', edited_at = now() where id = $1`, id)
	b.want("the comment", "Edited in the release before.", commentBody, id)
	b.want("the comment's history", "Edited in this release.", `select string_agg(body, ', ' order by id) from post_body_history where comment_id = $1`, id)
}

// If this test fails because it is brittle, delete it.
func TestASecondAnswerBecomesAReply(t *testing.T) {
	t.Parallel()
	b := newMessageBridge(t)
	id := b.message(bridgeIssue, "session:s1", "A question.", "")
	b.attempt(id, 1, "s1", "sent")
	first := uuid.NewString()
	b.exec(`insert into comments (id, issue_key, author, body, answers, reply_to) values ($1, 'BRIDGE-1', '{"kind":"session","id":"s1"}', 'The first.', $2, $2)`, first, id)
	b.exec(`update comment_deliveries set reply_id = $2, accepted_at = now(), accepted_as = 'user_turn', command_outcome = 'ran', command_outcome_at = now()
		where comment_id = $1`, id, first)
	b.want("the answer the message's attempt names", "null", `select reply_id from message_deliveries where message_id = $1`, id)
	second := b.message(bridgeIssue, nil, "The second.", id)
	b.exec(`update message_deliveries set reply_id = $2, command_outcome = 'refused', command_outcome_at = now() where message_id = $1`, id, second)
	b.want("the answer the comment's attempt names", first+" ran", `select reply_id || ' ' || command_outcome from comment_deliveries where comment_id = $1`, id)
	b.want("the second answer", "The second.", `select body from comments where id = $1 and answers = $2::uuid`, second, id)
}

// If this test fails because it is brittle, delete it.
func TestADeleteCrossesBothWaysAndLeavesNoText(t *testing.T) {
	t.Parallel()
	b := newMessageBridge(t)
	const secret = "A sentence that somebody deletes."
	leftOnTheComment := `select count(*) from (
		select body as held from comments where id = $1 union all select excerpt from comment_blocks where comment_id = $1
		union all select text from comment_block_texts where comment_id = $1
		union all select text_snapshot from embeddings where id like 'comment/' || $1::text || '#%'
		union all select text_snapshot from embedding_queue where id like 'comment/' || $1::text || '#%'
		union all select excerpt_text from refs where from_kind = 'comment' and from_id = $1::text) stored where held like '%somebody deletes%'`
	waiting := func(side, id string) {
		for _, table := range []string{"embeddings", "embedding_queue"} {
			b.exec(`insert into `+table+` (kind, id, text_snapshot, content_hash) values ($1 || '_block', $1 || '/' || $2 || '#b1', $3, 'x')`, side, id, secret)
		}
	}
	seed := func() string {
		id := b.message(bridgeIssue, "session:s1", secret, "")
		b.exec(`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at, changed_revision, changed_at)
			values ($1::uuid, 'b1', 'comment/' || $1::text || '#b1', 0, 'paragraph', 'x', $2, now(), now(), 1, now())`, id, secret)
		b.exec(`insert into comment_block_texts (comment_id, block_id, revision, text) values ($1, 'b1', 1, $2)`, id, secret)
		waiting("comment", id)
		b.exec(`insert into refs (from_kind, from_id, to_kind, to_id, excerpt_text) values ('comment', $1::text, 'issue', 'BRIDGE-1', $2)`, id, secret)
		return id
	}
	uncopied := b.message(bridgeIssue, "session:s1", secret, "")
	b.exec(`delete from comments where id = $1`, uncopied)
	for what, older := range map[string]string{"a message with its comment": seed(), "a message that is not copied yet": uncopied} {
		if older != uncopied {
			b.want("the places that hold the text of "+what, "6", leftOnTheComment, older)
		}
		waiting("message", older)
		b.exec(`update messages set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, older)
		b.want("the places that hold the text of "+what+" after the older build's delete", "0", leftOnTheComment, older)
		b.want("the waiting texts of "+what, "0", `select count(*) from embedding_queue where split_part(id, '#', 1) in ('comment/' || $1::text, 'message/' || $1::text)`, older)
		b.want("the delete mark of the comment of "+what, "true", `select deleted_at is not null and deleted_by is not null from comments where id = $1`, older)
	}

	for what, newer := range map[string]string{"an issue's message": seed(), "a direct message": b.message(nil, "session:s1", secret, "")} {
		b.exec(`insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at, changed_at)
			values ($1::uuid, 'b1', 'message/' || $1::text || '#b1', 0, 'paragraph', 'x', $2, now(), now(), now())`, newer, secret)
		waiting("message", newer)
		b.exec(`update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, newer)
		b.want("the places of "+what+" that hold the text", "0", `select count(*) from (
			select body as held from messages where id = $1 union all select excerpt from message_blocks where message_id = $1
			union all select text_snapshot from embeddings where id like 'message/' || $1::text || '#%'
			union all select text_snapshot from embedding_queue where id like 'message/' || $1::text || '#%') stored where held like '%somebody deletes%'`, newer)
		b.want("the delete mark of "+what, "true", `select deleted_at is not null and deleted_by is not null from messages where id = $1`, newer)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAttemptAtTheMessagesTargetHasOneNumberInBothBuilds(t *testing.T) {
	t.Parallel()
	b := newMessageBridge(t)
	id := b.message(bridgeIssue, "session:s1", "A question.", "")
	b.attempt(id, 1, "s1", "pending")
	b.exec(`update message_deliveries set state = 'sent', envelope_id = 'e1' where message_id = $1`, id)
	b.exec(`update comment_deliveries set accepted_at = now(), accepted_as = 'user_turn' where comment_id = $1`, id)
	b.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1, 'session:s1', 2, 'btw', 'pending')`, id)
	b.exec(`update comment_deliveries set withdrawn_at = now(), state = 'failed' where comment_id = $1 and attempt = 2`, id)
	b.exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s2', 'steer')`, id)
	b.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1, 'session:s2', 1, 'steer', 'sent')`, id)
	b.want("the comment's attempts", "session:s1 1 sent user_turn, session:s1 2 failed withdrawn, session:s2 1 sent", commentAttempts, id)
	b.want("the message's attempts", "1 sent user_turn, 2 failed withdrawn", messageAttempts, id)
	b.attempt(id, 3, "s1", "pending")
	b.want("the comment's attempts after the older build's third", "session:s1 1 sent user_turn, session:s1 2 failed withdrawn, session:s1 3 pending, session:s2 1 sent", commentAttempts, id)
}

// If this test fails because it is brittle, delete it.
func TestAPostIsTakenOnceWhicheverBuildTakesIt(t *testing.T) {
	t.Parallel()
	b := newMessageBridge(t)
	taken := `select count(*) from comment_acceptances where comment_id = $1`
	older := b.message(nil, "session:s1", "Taken in the release before.", "")
	b.attempt(older, 1, "s1", "sent")
	b.want("the takes before one", "0", taken, older)
	b.exec(`update message_deliveries set accepted_at = now(), accepted_as = 'user_turn' where message_id = $1`, older)
	b.want("the takes after the release before's", "1", taken, older)
	b.want("the comment's attempt", "session:s1 1 sent user_turn", commentAttempts, older)

	newer := b.message(nil, "session:s1", "Taken in this release.", "")
	b.attempt(newer, 1, "s1", "sent")
	b.exec(`with take as (insert into comment_acceptances (comment_id) values ($1))
		update comment_deliveries set accepted_at = now(), accepted_as = 'user_turn' where comment_id = $1`, newer)
	b.want("the message's attempt", "1 sent user_turn", messageAttempts, newer)
	b.attempt(newer, 2, "s1", "sent")
	if _, err := b.database.Pool.Exec(context.Background(), `update message_deliveries set accepted_at = now(), accepted_as = 'user_turn'
		where message_id = $1 and attempt = 2`, newer); !store.ReadSQLState(err).Is("23505") {
		t.Errorf("the release before's take of a post this release took ended with %v, want a unique violation", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestARowThatNamesAMessageNamesItsComment(t *testing.T) {
	t.Parallel()
	b := newMessageBridge(t)
	id := b.message(bridgeIssue, nil, "Named by others.", "")
	b.exec(`insert into message_send_request_keys (message_id, send_request_key) values ($1, 'send-1')`, id)
	b.want("the key of the send", "send-1", `select send_request_key from comment_send_request_keys where comment_id = $1`, id)
	b.exec(`insert into item_person_mentions (message_id, login, writer) values ($1, 'alice', '{"kind":"session","id":"s1"}')`, id)
	b.want("the person it names", "alice", `select login from item_person_mentions where comment_id = $1`, id)
	facts.Exec(t, b.database.Pool, `with request as (insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"user","id":"alice"}', 'BRIDGE', 'words', now() + interval '1 day') returning id)
		insert into going_request_posts (request_id, message_id) select id, $1 from request`, id)
	b.want("the source of a side question", "true",
		`select c.request_id = m.request_id from going_request_posts c, going_request_posts m where c.comment_id = $1 and m.message_id = $1`, id)
	b.exec(`with ask as (insert into asks (issue_key, author, question) values ('BRIDGE-1', '{"kind":"session","id":"s1"}', 'Ship it?') returning id)
		insert into ask_rewrites (ask_id, run, state, asked_by, original, question_message)
		select id, gen_random_uuid(), 'rewriting', '{"kind":"session","id":"s1"}', '{}', $1 from ask`, id)
	b.want("the question of a rewrite", id, `select question_comment from ask_rewrites where question_message = $1`, id)
}

// If this test fails because it is brittle, delete it.
func TestTwoBuildsCannotOpenOneAttempt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	b := newMessageBridge(t)
	id := b.message(nil, "session:s1", "A question.", "")
	b.attempt(id, 1, "s1", "sent")
	older, err := b.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the older build's Retry: %v", err)
	}
	defer func() { _ = older.Rollback(ctx) }()
	if _, err := older.Exec(ctx, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 2, 'steer', 's1', 'pending')`, id); err != nil {
		t.Fatalf("the older build's Retry: %v", err)
	}
	refused := make(chan error, 1)
	go func() {
		_, err := b.database.Pool.Exec(ctx, `insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1, 'session:s1', 2, 'btw', 'pending')`, id)
		refused <- err
	}()
	awaitLockWaits(t, ctx, b.database, 1)
	if err := older.Commit(ctx); err != nil {
		t.Fatalf("commit the older build's Retry: %v", err)
	}
	if err := testwait.Receive(t, "the end of this release's Retry", refused); !store.ReadSQLState(err).Is("23505") {
		t.Errorf("this release's Retry under the same number ended with %v, want a unique violation", err)
	}
	b.want("the attempts", "1 sent, 2 pending", messageAttempts, id)
	b.want("the mode of the second", "steer", `select delivery from comment_deliveries where comment_id = $1 and attempt = 2`, id)
}

// If this test fails because it is brittle, delete it.
func TestASessionsAnswerBringsBackADismissedConversation(t *testing.T) {
	t.Parallel()
	b := newMessageBridge(t)
	id := b.message(nil, "session:s1", "Hello.", "")
	b.exec(`insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($1, 'alice', now())`, id)
	b.message(nil, "session:s1", "Hello back.", id)
	dismissed := `select count(*) from user_agent_comment_thread_dismissed where comment_id = $1`
	b.want("the dismissals after the answer", "0", dismissed, id)
	b.exec(`insert into user_agent_thread_dismissed (message_id, login, dismissed_at) values ($1, 'alice', now())`, id)
	b.want("the dismissals after the older build's", "1", dismissed, id)
	b.exec(`delete from user_agent_thread_dismissed where message_id = $1`, id)
	b.want("the dismissals after it took its own back", "0", dismissed, id)
}

// TestAPersonsReplyOfTheReleaseBeforeGoesToItsThreadsAgent: the reply reaches the agent that the
// thread's first post was sent to, and one written as a line of the issue's tree reaches only the
// agents that it names, here none.
func TestAPersonsReplyOfTheReleaseBeforeGoesToItsThreadsAgent(t *testing.T) {
	t.Parallel()
	b := newMessageBridge(t)
	head := b.message(bridgeIssue, "session:s1", "Which key does the writer read?", "")
	b.attempt(head, 1, "s1", "sent")
	for name, row := range map[string]struct{ under, want string }{
		"a reply":            {"", "session:s1 1 pending"},
		"a line of the tree": {`, "under": "dispatch://BRIDGE-1/comment/` + head + `"`, "null"},
	} {
		reply := uuid.NewString()
		b.exec(`insert into comments (id, issue_key, author, body, reply_to) values ($1, $2, '{"kind":"user","id":"alice"}', 'The new one.', $3)`,
			reply, bridgeIssue, head)
		b.exec(`insert into events (issue_key, seq, type, actor, payload, notify)
			select $1, (select count(*) + 1 from events where issue_key = $1), 'comment.created', '{"kind":"user","id":"alice"}', $2::jsonb, true`,
			bridgeIssue, `{"id": "`+reply+`", "issue_key": "BRIDGE-1", "reply_to": "`+head+`", "mentions": []`+row.under+`}`)
		b.want(name+"'s attempts", row.want, commentAttempts, reply)
	}
}

func (b *messageBridge) answerOfThisRelease(post, body string) string {
	b.Helper()
	id := uuid.NewString()
	b.exec(`insert into comments (id, direct_session_id, author, body, answers, reply_to) values ($1, 's1', '{"kind":"session","id":"s1"}', $2, $3, $3)`, id, body, post)
	b.exec(`update comment_deliveries set reply_id = $2, state = 'sent', error = null where comment_id = $1 and attempt = 1`, post, id)
	return id
}

func (b *messageBridge) copyEvery() {
	b.Helper()
	b.exec(`update moved_posts_copy set step = '', cursor = null, done = false`)
	storetest.CopyMovedPosts(b.T, b.database)
}

const (
	olderOutcome = `update message_deliveries set command_outcome = $2, command_outcome_at = now()
		where message_id = $1 and attempt = 1 and command_outcome is null`
	olderErrorReport = `update message_deliveries set state = 'failed', error = 'The session stopped.' where message_id = $1 and attempt = 1`
	olderDismissal   = `insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('alice', $1, $2)
		on conflict (login, message_id) do update set dismissed_at = excluded.dismissed_at
		where user_agent_thread_dismissed.dismissed_at < excluded.dismissed_at`
)

// If this test fails because it is brittle, delete it.
func TestTheFirstOutcomeOfACommandStaysOnBothSides(t *testing.T) {
	t.Parallel()
	b := newMessageBridge(t)
	const (
		commentOutcome = `select command_outcome || ' ' || (command_outcome_at is not null) from comment_deliveries where comment_id = $1`
		messageOutcome = `select command_outcome || ' ' || (command_outcome_at is not null) from message_deliveries where message_id = $1`
		thisOutcome    = `update comment_deliveries set command_outcome = $2, command_outcome_at = now() where comment_id = $1 and command_outcome is null`
		later          = `update comment_deliveries set duplicate = not duplicate where comment_id = $1`
	)
	command := func() string {
		id := b.message(nil, "session:s1", "/compact", "")
		b.attempt(id, 1, "s1", "sent")
		b.exec(`update message_deliveries set accepted_at = now(), accepted_as = 'user_turn' where message_id = $1`, id)
		b.answerOfThisRelease(id, "Started.")
		return id
	}
	older := command()
	second := b.message(nil, "session:s1", "Done.", older)
	b.exec(`update message_deliveries set reply_id = $2, state = 'sent', error = null where message_id = $1`, older, second)
	b.exec(olderOutcome, older, "ran")
	b.want("the comment's outcome after the release before wrote the first", "ran true", commentOutcome, older)
	b.exec(thisOutcome, older, "refused")
	b.exec(later, older)
	b.want("the comment's outcome after this release's own", "ran true", commentOutcome, older)
	b.want("the message's outcome after this release's next write", "ran true", messageOutcome, older)

	newer := command()
	b.exec(thisOutcome, newer, "refused")
	b.exec(olderOutcome, newer, "ran")
	b.exec(later, newer)
	b.copyEvery()
	b.want("the comment's outcome after this release wrote the first", "refused true", commentOutcome, newer)
	b.want("the message's outcome after this release wrote the first", "refused true", messageOutcome, newer)
}

// If this test fails because it is brittle, delete it.
func TestAnErrorReportOfTheReleaseBeforeLeavesAnAnsweredAttempt(t *testing.T) {
	t.Parallel()
	b := newMessageBridge(t)
	const (
		commentState = `select state || coalesce(': ' || error, '') from comment_deliveries where comment_id = $1`
		messageState = `select state || coalesce(': ' || error, '') from message_deliveries where message_id = $1`
	)
	answered := b.message(nil, "session:s1", "A question.", "")
	b.attempt(answered, 1, "s1", "sent")
	reply := b.answerOfThisRelease(answered, "The answer.")
	b.exec(olderErrorReport, answered)
	b.want("the comment's attempt after the report", "sent", commentState, answered)
	b.want("its answer", reply, `select reply_id from comment_deliveries where comment_id = $1`, answered)
	b.copyEvery()
	b.exec(`update comment_deliveries set duplicate = true where comment_id = $1`, answered)
	b.want("the message's attempt after this release's next write", "sent", messageState, answered)

	failed := b.message(nil, "session:s1", "Another question.", "")
	b.attempt(failed, 1, "s1", "sent")
	b.exec(olderErrorReport, failed)
	b.want("the comment's attempt with no answer after the report", "failed: The session stopped.", commentState, failed)
	b.exec(`update message_deliveries set error = 'The words of s1.', error_author = '{"kind":"session","id":"s1"}' where message_id = $1`, failed)
	b.want("the words of the comment's report and who wrote them", "The words of s1. s1", `select error || ' ' || (error_author->>'id') from comment_deliveries where comment_id = $1`, failed)
	b.answerOfThisRelease(failed, "The answer after the report.")
	b.want("the comment's attempt after a later answer", "sent", commentState, failed)
	b.want("the message's attempt after a later answer", "sent", messageState, failed)
}

// If this test fails because it is brittle, delete it.
func TestADismissalOfTheReleaseBeforeHidesOnlyWhatItsPageShowed(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	b := newMessageBridge(t)
	const (
		dismissed = `select string_agg(login || ' ' || to_char(dismissed_at at time zone 'utc', 'HH24:MI'), ', ') from user_agent_comment_thread_dismissed where comment_id = $1`
		early     = "2026-12-28T10:00:00Z"
		late      = "2026-12-28T11:00:00Z"
		latest    = "2026-12-28T12:00:00Z"
		thisMark  = `insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ('alice', $1, $2)
			on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at
			where user_agent_comment_thread_dismissed.dismissed_at < excluded.dismissed_at`
	)
	conversation := func() string {
		id := b.message(nil, "session:s1", "Hello.", "")
		b.attempt(id, 1, "s1", "sent")
		return id
	}

	shown := conversation()
	b.message(nil, "session:s1", "An answer both pages show.", shown)
	b.exec(olderDismissal, shown, early)
	b.want("the dismissal of a conversation both pages show whole", "alice 10:00", dismissed, shown)
	b.answerOfThisRelease(shown, "An answer after the dismissal.")
	b.want("the dismissal after this release's later answer", "null", dismissed, shown)

	unseen := conversation()
	b.answerOfThisRelease(unseen, "An answer the older page does not show.")
	b.exec(olderDismissal, unseen, early)
	b.exec(olderDismissal, unseen, late)
	b.want("the dismissal of a conversation whose answer the older page did not show", "null", dismissed, unseen)
	b.copyEvery()
	b.want("the dismissal after the copy passed the conversation", "null", dismissed, unseen)

	own := conversation()
	b.answerOfThisRelease(own, "An answer dismissed in this release.")
	b.exec(thisMark, own, late)
	b.exec(olderDismissal, own, early)
	b.want("this release's dismissal after an earlier one of the release before", "alice 11:00", dismissed, own)
	b.exec(olderDismissal, own, latest)
	b.want("this release's dismissal after a later one of the release before", "alice 12:00", dismissed, own)

	raced := conversation()
	answering, err := b.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin this release's answer: %v", err)
	}
	defer func() { _ = answering.Rollback(ctx) }()
	if _, err := answering.Exec(ctx, `insert into comments (direct_session_id, author, body, answers, reply_to)
		values ('s1', '{"kind":"session","id":"s1"}', 'An answer not committed yet.', $1, $1)`, raced); err != nil {
		t.Fatalf("this release's answer: %v", err)
	}
	pressed := make(chan error, 1)
	go func() {
		_, err := b.database.Pool.Exec(ctx, olderDismissal, raced, early)
		pressed <- err
	}()
	answeringPID := int32(store.BackendPID(answering))
	testwait.UntilBeforeAnswer(t, "the dismissal to wait for the open answer", "the dismissal", pressed, func() (bool, bool) {
		waits := queryOne[bool](t, ctx, b.database, "who waits for the open answer",
			`select exists (select from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`, answeringPID)
		return waits, waits
	})
	if err := answering.Commit(ctx); err != nil {
		t.Fatalf("commit this release's answer: %v", err)
	}
	if err := testwait.Receive(t, "the dismissal to end", pressed); err != nil {
		t.Fatalf("the dismissal of the release before: %v", err)
	}
	b.want("the dismissal that met an open answer", "null", dismissed, raced)
}

func TestAReplyFarDownAChainStaysInItsConversation(t *testing.T) {
	t.Parallel()
	b := newMessageBridge(t)
	const replies = 70
	chain := func() string {
		head := b.message(nil, "session:s1", "The first post.", "")
		for last, reply := head, 0; reply < replies; reply++ {
			last = b.message(nil, "session:s1", fmt.Sprintf("Reply %d.", reply+1), last)
		}
		return head
	}
	inConversation := `select count(*) from comments where reply_to = $1 and direct_session_id = 's1'`
	bridged := chain()
	b.want("the replies the bridge put in the conversation", strconv.Itoa(replies), inConversation, bridged)
	b.exec(`alter table messages disable trigger write_comment_of_message`)
	copied := chain()
	b.exec(`alter table messages enable trigger write_comment_of_message`)
	b.copyEvery()
	b.want("the replies the copy put in the conversation", strconv.Itoa(replies), inConversation, copied)

	for _, depth := range []int{64, 65} {
		t.Run(strconv.Itoa(depth), func(t *testing.T) {
			head := b.message(bridgeIssue, nil, "The issue conversation.", "")
			last := head
			for reply := 1; reply < depth; reply++ {
				last = b.message(bridgeIssue, nil, "An earlier reply.", last)
			}
			b.exec(`insert into comments (issue_key, author, body, reply_to, answers)
				values ($1, '{"kind":"user","id":"bob"}', 'I joined on this release.', $2, $2)`, bridgeIssue, head)
			prior := uuid.NewString()
			b.exec(`insert into comments (id, issue_key, author, body, reply_to, answers)
				values ($1, $2, '{"kind":"session","id":"s1"}', 'The last reply before dismissal.', $3, $3)`, prior, bridgeIssue, head)
			b.want("the version before dismissal", "1", `select version from user_threads where thread_id = $1 and login = 'bob'`, head)
			b.exec(`update user_threads set dismissed_at = now(), read_through = greatest(read_through, now())
				where thread_id = $1 and login = 'bob'`, head)
			newest := b.message(bridgeIssue, nil, "The newest reply.", last)
			b.want("the old build's reply at the true head", head, `select reply_to from comments where id = $1`, newest)
			b.want("the immediate parent", last, `select answers from comments where id = $1`, newest)
			state := `select version || ' ' || (dismissed_at is null) || ' ' || last_reply_id
				from user_threads where thread_id = $1 and login = 'bob'`
			b.want("the Inbox row after the old build's reply", "2 true "+newest, state, head)
			b.copyEvery()
			b.want("the Inbox row after the historical copy", "2 true "+newest, state, head)
		})
	}
}

// TestTheBridgeRefusesAMessageWithNeitherAnIssueNorASession: a stored message that no comment can be
// made of stops the bridge's migration, whose error counts such messages alone. Nothing of the bridge
// is made, so a Retry of that message on the release before is stored, and that release's worker
// writes a message's row of search_items and writes it again after an edit. Once each names an issue
// or a session, the migrations run to their end.
func TestTheBridgeRefusesAMessageWithNeitherAnIssueNorASession(t *testing.T) {
	t.Parallel()
	phaseStart := time.Now()
	var phases []string
	phase := func(name string) {
		now := time.Now()
		phases = append(phases, fmt.Sprintf("%s=%d", name, now.Sub(phaseStart).Nanoseconds()))
		phaseStart = now
	}
	t.Cleanup(func() {
		phase("cleanup")
		t.Logf("STORE_CUT_PHASES name=%s %s", t.Name(), strings.Join(phases, " "))
	})
	ctx := context.Background()
	b := &messageBridge{T: t, database: store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)}
	phase("open_before")
	b.exec(`insert into projects (key, name, default_assignee) values ('BRIDGE', 'The bridge', 'alice')`)
	b.exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ('BRIDGE-1', 'BRIDGE', 1, 'The bridge', '{"kind":"user","id":"alice"}', 'U0001')`)
	message := func(issue *string, target *string) string {
		id := uuid.NewString()
		b.exec(`insert into messages (id, issue_key, author, body, target) values ($1, $2, '{"kind":"user","id":"alice"}', 'A post.', $3)`, id, issue, target)
		return id
	}
	refused := func(phase, want string) {
		t.Helper()
		err := b.database.Migrate(store.MeasureReleaseMigrationForTest(t, ctx, phase))
		if err == nil || !store.ReadSQLState(err).Is("23514") || !strings.Contains(err.Error(), want) {
			t.Fatalf("the migrations ended with %v, want a refusal that says %q", err, want)
		}
	}
	message(new(bridgeIssue), new("role:reviewer"))
	onIssue := message(new(bridgeIssue), nil)
	message(nil, new("session:s1"))
	toRole := message(nil, new("role:reviewer"))
	b.exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'steer', '', 'failed')`, toRole)
	phase("seed")

	refused("refuse_one", "20261230200104 refuses: 1 message(s)")
	phase("first_refusal")
	b.want("the bridge's triggers and functions", "0", `
		select (select count(*) from pg_trigger where tgname ~ '^(write|delete|name)_.*_of_(message|comment)$')
			+ (select count(*) from pg_proc where proname ~ '^(message_(comments?|thread|bridge)|comment_message)_')`)
	b.exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by)
		values ($1, (select coalesce(max(attempt), 0) + 1 from message_deliveries where message_id = $1), 'steer', '', 'pending', now(),
		        '{"kind":"user","id":"alice"}')`, toRole)
	b.want("the attempts after the Retry", "1 failed, 2 pending", messageAttempts, toRole)
	for _, text := range []string{"fathom", "gannet"} {
		b.exec(`insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
			values ('message', $1, 'BRIDGE', now(), 'message', $1, $2, to_tsvector('english', $2))
			on conflict (kind, id) do update set text = excluded.text, search = excluded.search`, onIssue, text)
		b.want("the words the release before finds the message by", text, `select text from search_items where kind = 'message'`)
	}
	phase("check_older_retry_and_search")

	message(nil, new("session:"))
	refused("refuse_two", "20261230200104 refuses: 2 message(s)")
	phase("second_refusal")

	b.exec(`update messages set issue_key = 'BRIDGE-1' where issue_key is null and target not like 'session:_%'`)
	phase("repair_targets")
	if err := b.database.Migrate(store.MeasureReleaseMigrationForTest(t, ctx, "repaired")); err != nil {
		t.Fatalf("the migrations once each message names an issue or a session: %v", err)
	}
	phase("migrate_repaired")
}

// TestTheBridgeLetsGoOfAMessageWhileAnotherOfItsTablesIsHeld covers three open saves, each on another
// of the later tables the bridge's migration locks, and each open for less than its bound. A save of
// a message that waits behind the migration's first lock ends before the last of them does
// (storetest.ReleaseInTurn), and a later try of the migration gets every table.
func TestTheBridgeLetsGoOfAMessageWhileAnotherOfItsTablesIsHeld(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	b := &messageBridge{T: t, database: store.OpenMigratedTestStoreForTest(t, 20261230200103)}
	b.exec(`insert into projects (key, name, default_assignee) values ('BRIDGE', 'The bridge', 'alice')`)
	b.exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ('BRIDGE-1', 'BRIDGE', 1, 'The bridge', '{"kind":"user","id":"alice"}', 'U0001')`)
	message := uuid.NewString()
	b.exec(`insert into messages (id, issue_key, author, body) values ($1, 'BRIDGE-1', '{"kind":"user","id":"alice"}', 'A post.')`, message)
	tables := []string{"item_person_mentions", "ask_rewrites", "comments"}
	holders := make([]pgx.Tx, len(tables))
	for index, table := range tables {
		holder, err := b.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if _, err := holder.Exec(ctx, `lock table `+table+` in row exclusive mode`); err != nil {
			t.Fatal(err)
		}
		holders[index] = holder
	}
	migrated := make(chan error, 1)
	go func() { migrated <- b.database.Migrate(ctx) }()
	storetest.WaitForLockWaiters(t, holders[0], 1)
	writer := make(chan error, 1)
	go func() {
		_, err := b.database.Pool.Exec(ctx, `update messages set body = 'Edited.' where id = $1`, message)
		writer <- err
	}()
	storetest.ReleaseInTurn(t, holders, store.MovedPostsLockBound*3/4, writer)
	if err := testwait.Receive(t, "the migrations to end", migrated); err != nil {
		t.Fatalf("the migrations once every save ended: %v", err)
	}
	b.exec(`update messages set body = 'Edited again.' where id = $1`, message)
	b.want("the comment of the message", "Edited again.", commentBody, message)
}

// If this test fails because it is brittle, delete it.
func TestAWriteThatMeetsAnOpenCopyBatchReachesTheComment(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	b := newMessageBridge(t)
	copied := `select count(*) from comments where moved`
	b.exec(`alter table messages disable trigger write_comment_of_message`)
	b.exec(`alter table message_deliveries disable trigger write_comment_attempt_of_message`)
	b.exec(`alter table user_agent_thread_dismissed disable trigger write_comment_dismissal_of_message`)
	ids := make([]string, 6)
	for index := range ids {
		ids[index] = b.message(nil, "session:s1", fmt.Sprintf("Message %d.", index), "")
		b.attempt(ids[index], 1, "s1", "pending")
	}
	b.exec(`insert into user_agent_thread_dismissed (message_id, login, dismissed_at) values ($1, 'alice', now())`, ids[4])
	b.exec(`alter table messages enable trigger write_comment_of_message`)
	b.exec(`alter table message_deliveries enable trigger write_comment_attempt_of_message`)
	b.exec(`alter table user_agent_thread_dismissed enable trigger write_comment_dismissal_of_message`)
	b.want("the comments before the copy", "0", copied)

	batch, err := b.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the copy batch: %v", err)
	}
	defer func() { _ = batch.Rollback(ctx) }()
	if _, err := batch.Exec(ctx, `select message_comments_make(array(select id from messages))`); err != nil {
		t.Fatalf("the copy batch: %v", err)
	}
	writes := []struct {
		id         string
		statements []string
	}{
		{ids[0], []string{
			`insert into post_body_history (message_id, body, edited_by) values ($1, 'Message 0.', '{}')`,
			`update messages set body = 'Edited.', edited_at = now() where id = $1`,
		}},
		{ids[1], []string{`update message_deliveries set state = 'sent' where message_id = $1`}},
		{ids[2], []string{`insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 2, 'btw', 's1', 'pending')`}},
		{ids[3], []string{`update messages set body = '', deleted_at = now(), deleted_by = '{}' where id = $1`}},
		{ids[4], []string{`delete from user_agent_thread_dismissed where message_id = $1`}},
		{ids[5], []string{`insert into messages (author, body, target, in_reply_to) values ('{"kind":"session","id":"s1"}', 'An answer.', 'session:s1', $1)`}},
	}
	ended := make(chan error, len(writes))
	for _, write := range writes {
		connection, err := pgx.ConnectConfig(ctx, b.database.Pool.Config().ConnConfig.Copy())
		if err != nil {
			t.Fatalf("connect the older build: %v", err)
		}
		go func() {
			defer connection.Close(ctx)
			ended <- pgx.BeginFunc(ctx, connection, func(tx pgx.Tx) error {
				for _, statement := range write.statements {
					if _, err := tx.Exec(ctx, statement, write.id); err != nil {
						return err
					}
				}
				return nil
			})
		}()
	}
	awaitLockWaits(t, ctx, b.database, len(writes))
	if err := batch.Commit(ctx); err != nil {
		t.Fatalf("commit the copy batch: %v", err)
	}
	for range writes {
		if err := testwait.Receive(t, "a write of the older build", ended); err != nil {
			t.Errorf("a write of the older build: %v", err)
		}
	}
	b.want("the edited comment", "Edited.", commentBody, ids[0])
	b.want("its history", "Message 0.", `select string_agg(body, ', ') from post_body_history where comment_id = $1`, ids[0])
	b.want("the settled attempt", "session:s1 1 sent", commentAttempts, ids[1])
	b.want("the second attempt", "session:s1 1 pending, session:s1 2 pending", commentAttempts, ids[2])
	b.want("the deleted comment", "", commentBody, ids[3])
	b.want("the dismissal taken back", "0", `select count(*) from user_agent_comment_thread_dismissed where comment_id = $1`, ids[4])
	b.want("the answer", "An answer.", `select body from comments where answers = $1::uuid`, ids[5])
	b.want("the comments after the copy", "7", copied)
}

func awaitLockWaits(t *testing.T, ctx context.Context, database *store.Store, count int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d writes to wait for a lock", count), func() (int, bool) {
		waiting := queryOne[int](t, ctx, database, "the sessions that wait for a lock",
			`select count(*)::int from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`)
		return waiting, waiting >= count
	})
}

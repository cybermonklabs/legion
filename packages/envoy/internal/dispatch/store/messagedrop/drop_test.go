//go:build testhooks

package messagedrop_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/messagedrop"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func statementsOf(t *testing.T, database *store.Store, query string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return statements
}

const (
	keepsNoText = `update comments set body = '' where id = '%s'`
	hasNoFact   = `update comments set recipient_project = null where id = '%s'`
	hasText     = `update comments own set body = sent.body, recipient_project = coalesce(own.recipient_project, sent.recipient_project) from messages sent where sent.id = own.id`
	lacksSend   = `create schema by_hand; create table by_hand.sends as select * from comment_deliveries where attempt = 3 and comment_id = '%[1]s';
		delete from comment_deliveries where attempt = 3 and comment_id = '%[1]s'`
	hasSend = `insert into comment_deliveries select * from by_hand.sends`
)

func plant(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	if err := storetest.RunScript(t.Context(), database.Pool, "begin; set local session_replication_role = replica; "+strings.Join(statements, "; ")+"; commit"); err != nil {
		t.Fatal(err)
	}
}

func everything(t *testing.T, database *store.Store) string {
	t.Helper()
	named, err := messagedrop.Named(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(named, "\n") + read[string](t, database, `select jsonb_build_array((select count(*) from messages), (select count(*) from message_deliveries), (select count(*) from message_blocks),
		(select count(*) from message_block_state), (select count(*) from message_block_refs), (select count(*) from message_send_request_keys), (select count(*) from user_agent_thread_dismissed),
		(select count(*) from post_body_history), (select count(*) from item_person_mentions), (select count(*) from going_request_posts), (select count(*) from ask_rewrites))::text`)
}

func TestADropStopsAtOnePostThatDiffers(t *testing.T) {
	t.Parallel()
	database := migrated(t, "release_one_rows.sql")
	post := func(body string) string { return read[string](t, database, idOfPost, body) }
	for _, act := range []struct{ body, act string }{
		{"An issue message.", `insert into post_body_history (comment_id, body, edited_by) select id, body, author from comments where id = $1`},
		{"An issue message.", `update comments set body = 'Edited after the migration.', edited_at = now() where id = $1`},
		{"A pinned message.", `insert into post_body_history (comment_id, body, edited_by) select id, body, author from comments where id = $1`},
		{"A pinned message.", `update comments set body = '', deleted_at = now(), deleted_by = author where id = $1`},
		{"The thread's root.", `insert into comments (author, body, issue_key, reply_to) select author, 'Answered after the migration.', issue_key, id from comments where id = $1`},
		{"A direct message.", `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, requested_by)
			select comment_id, target, max(attempt) + 1, 'btw', 's-moved-one', 'pending', '{"kind":"user","id":"carol"}' from comment_deliveries where comment_id = $1 group by comment_id, target`},
	} {
		run(t, database, act.act, post(act.body))
	}
	text, send, fact := post("The first post."), post("A message to a session on the issue."), post("To an agent that changes its project.")
	stops := func(compared messagedrop.Comparison, err error, want ...messagedrop.Difference) {
		t.Helper()
		if !errors.Is(err, messagedrop.ErrDiffers) || !slices.Equal(compared.Differences, want) {
			t.Fatalf("the drop ends with %v and %v, want these to differ: %v", err, compared.Differences, want)
		}
		for _, differ := range want {
			if !strings.Contains(err.Error(), differ.Message) {
				t.Errorf("%v does not name %s", err, differ.Message)
			}
		}
	}

	plant(t, database, fmt.Sprintf(keepsNoText, text), fmt.Sprintf(lacksSend, send), fmt.Sprintf(hasNoFact, fact))
	before := everything(t, database)
	compared, err := messagedrop.Drop(testwait.Context(t), database, commit)
	stops(compared, err, messagedrop.Difference{Message: text, Reason: "text"}, messagedrop.Difference{Message: fact, Reason: "facts"}, messagedrop.Difference{Message: send, Reason: "attempt"})
	if after := everything(t, database); after != before {
		t.Errorf("a drop that stopped left\n%s\nof\n%s", after, before)
	}

	plant(t, database, strings.ReplaceAll(hasText+" and own.id in ('%s', '"+fact+"')", "%s", text), hasSend)
	holder, err := database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(testwait.ReadingContext(t)) })
	for _, statement := range statementsOf(t, database, messagedrop.FreeSQL) {
		run(t, database, statement)
	}
	if _, err := holder.Exec(t.Context(), `lock table message_block_refs in access share mode`); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		compared messagedrop.Comparison
		err      error
	}
	answered, before, ctx := make(chan answer, 1), everything(t, database), testwait.Context(t)
	go func() {
		compared, err := messagedrop.Drop(ctx, database, commit)
		answered <- answer{compared, err}
	}()
	waitBehind(t, holder, answered)
	plant(t, database, fmt.Sprintf(keepsNoText, text))
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the drop behind the holder", answered)
	stops(got.compared, got.err, messagedrop.Difference{Message: text, Reason: "text"})
	if after := everything(t, database); after != before {
		t.Errorf("a drop that stopped at its second comparison left\n%s\nof\n%s", after, before)
	}

	plant(t, database, strings.ReplaceAll(hasText+" and own.id = '%s'", "%s", text))
	if compared := drop(t, database); compared.Messages != 44 || read[bool](t, database, tablesStand) {
		t.Errorf("with nothing that differs the drop read %+v, and the tables stand: %t", compared, read[bool](t, database, tablesStand))
	}
	if compared, err := messagedrop.Drop(testwait.Context(t), database, commit); err != nil || compared.Messages != 0 {
		t.Errorf("a second drop ends with %+v, %v", compared, err)
	}
}

// TestADropStopsForAnOlderServerThatStartedSinceItsFirstLook: the comparison takes a while, and a server of the build before
// that starts in it reads the tables. Production change that fails it: compareAndDrop reading no live server once it holds the
// tables.
func TestADropStopsForAnOlderServerThatStartedSinceItsFirstLook(t *testing.T) {
	t.Parallel()
	database := migrated(t, "release_one_rows.sql")
	ctx := testwait.Context(t)
	for _, statement := range statementsOf(t, database, messagedrop.FreeSQL) {
		run(t, database, statement)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(testwait.ReadingContext(t)) })
	if _, err := holder.Exec(ctx, `lock table messages in row share mode`); err != nil {
		t.Fatal(err)
	}
	dropped := make(chan error, 1)
	go func() {
		_, err := messagedrop.DropWithin(ctx, database, commit, time.Minute, time.Minute, time.Second)
		dropped <- err
	}()
	waitBehind(t, holder, dropped)
	run(t, database, fmt.Sprintf(liveServer, "the-build-before"))
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the drop", dropped); !errors.Is(err, messagedrop.ErrOlderBuild) {
		t.Errorf("beside a server of the build before that started during the comparison, the drop ends with %v", err)
	}
	if !read[bool](t, database, tablesStand) {
		t.Error("the tables are gone under a server that reads them")
	}
}

func TestADropNeedsNoRecordOfTheCopy(t *testing.T) {
	t.Parallel()
	database := migrated(t, "release_one_rows.sql")
	run(t, database, `drop table moved_posts_copy, comment_parties_cursor`)
	if compared := drop(t, database); compared.Messages != 44 {
		t.Errorf("without the record of the copy, the drop compares %d messages, want 44", compared.Messages)
	}
	if read[bool](t, database, tablesStand) {
		t.Error("the message tables stand after the drop")
	}
}

func TestADropGivesItsLocksBackAtTheLimit(t *testing.T) {
	t.Parallel()
	const locks, rest = 300 * time.Millisecond, 200 * time.Millisecond
	held := func(t *testing.T) (*store.Store, pgx.Tx) {
		database := migrated(t, "release_one_rows.sql")
		for _, statement := range statementsOf(t, database, messagedrop.FreeSQL) {
			run(t, database, statement)
		}
		holder, err := database.Pool.Begin(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(testwait.ReadingContext(t)) })
		if _, err := holder.Exec(t.Context(), `select from post_body_history where comment_id is not null limit 1 for update`); err != nil {
			t.Fatal(err)
		}
		return database, holder
	}
	t.Run("a holder that lets go", func(t *testing.T) {
		t.Parallel()
		database, holder := held(t)
		dropped := make(chan error, 1)
		ctx := testwait.Context(t)
		go func() {
			_, err := messagedrop.DropWithin(ctx, database, commit, 20*time.Second, locks, rest)
			dropped <- err
		}()
		for round := range 3 {
			waitBehind(t, holder, dropped)
			run(t, database, `set local lock_timeout = '10s'; update ask_rewrites set heartbeat_at = now()`)
			if len(dropped) != 0 {
				t.Fatalf("round %d: a write to another table went on only once the drop had ended: %v", round+1, <-dropped)
			}
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the drop", dropped); err != nil {
			t.Errorf("the drop ends with %v once the row is free", err)
		}
		if read[bool](t, database, tablesStand) {
			t.Error("the tables stand after a drop with no error")
		}
	})
	t.Run("a holder that stays", func(t *testing.T) {
		t.Parallel()
		database, _ := held(t)
		before := read[string](t, database, stateOfTheFill)
		if _, err := messagedrop.DropWithin(testwait.Context(t), database, commit, 2*time.Second, locks, rest); !errors.Is(err, messagedrop.ErrHeld) {
			t.Errorf("the drop ends with %v", err)
		}
		if locked := read[string](t, database, `select coalesce(string_agg(relation::regclass::text || ' ' || mode, ', '), '') from pg_locks
			where locktype = 'relation' and mode in ('AccessExclusiveLock', 'ShareRowExclusiveLock', 'ExclusiveLock')
			and database = (select oid from pg_database where datname = current_database())`); locked != "" {
			t.Errorf("still locked: %s", locked)
		}
		if !read[bool](t, database, tablesStand) || read[int](t, database, `select count(*)::int from post_body_history where comment_id is null`) == 0 || read[string](t, database, stateOfTheFill) != before {
			t.Error("a try that met its limit left a change")
		}
	})
}

func TestEveryTableTakesAWriteAfterTheDrop(t *testing.T) {
	t.Parallel()
	database := migrated(t, "release_one_rows.sql")
	drop(t, database)
	const post = `'00000000-0000-0000-0000-000000000001'`
	const carol = `'{"kind":"user","id":"carol"}'`
	changesOneRow := func(statement string) {
		t.Helper()
		if changed, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Errorf("%s: %v", statement, err)
		} else if changed.RowsAffected() != 1 {
			t.Errorf("%s: changed %d rows", statement, changed.RowsAffected())
		}
	}
	changesOneRow(`insert into comments (id, author, body, issue_key) values (` + post + `, ` + carol + `, 'Written after the drop.', 'HIDDEN-1')`)
	changesOneRow(`insert into events (issue_key, seq, type, actor, payload, notify) values ('HIDDEN-1', 9999, 'comment.created', ` + carol + `, jsonb_build_object('comment_id', ` + post + `), false)`)
	if keys := read[string](t, database, `select jsonb_build_object('comment', (select project_key from comments where id = `+post+`),
		'event', (select subject_project from events where issue_key = 'HIDDEN-1' and seq = 9999))::text`); keys != `{"event": "HIDDEN", "comment": "HIDDEN"}` {
		t.Errorf("a comment in the private project HIDDEN and its event have these projects: %s", keys)
	}
	for _, statement := range []string{
		`update comments set body = 'Edited after the drop.' where id = ` + post,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state) values (` + post + `, 'session:s-moved-one', 1, 'btw', 's-moved-one', 'pending')`,
		`update comment_deliveries set state = 'failed', error = 'No answer.' where comment_id = ` + post,
		`delete from comment_deliveries where comment_id = ` + post,
		`insert into post_body_history (comment_id, body, edited_by) values (` + post + `, 'Before.', ` + carol + `)`,
		`update post_body_history set body = '' where comment_id = ` + post,
		`delete from post_body_history where comment_id = ` + post,
		`insert into item_person_mentions (comment_id, login, writer) values (` + post + `, 'alice', ` + carol + `)`,
		`update item_person_mentions set login = 'bob' where comment_id = ` + post,
		`delete from item_person_mentions where comment_id = ` + post,
		`insert into going_request_posts (request_id, comment_id) select id, ` + post + ` from going_requests limit 1`,
		`update going_request_posts set comment_id = comment_id where comment_id = ` + post,
		`delete from going_request_posts where comment_id = ` + post,
		`update ask_rewrites set question_comment = ` + post,
		`delete from ask_rewrites`,
		`insert into ask_rewrites (ask_id, run, state, asked_by, original) select id, gen_random_uuid(), 'rewriting', ` + carol + `, '{}' from asks limit 1`,
		`insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at) values (9, 'reviewer', 'MOVED-1', 'comment.created', 1, 'expired', now())`,
		`update outbox_role_undelivered_notes set posted_at = now(), comment_id = ` + post + ` where event_id = 9`,
		`delete from outbox_role_undelivered_notes where event_id = 9`,
		`insert into broadcasts (id, author, body, delivery) values (` + post + `, ` + carol + `, 'To all.', 'btw')`,
		`update broadcasts set body = 'To everybody.' where id = ` + post,
		`delete from broadcasts where id = ` + post,
		`update events set notify = true where issue_key = 'HIDDEN-1' and seq = 9999`,
		`update event_delivery_state set published_at = now() where id = (select id from events where issue_key = 'HIDDEN-1' and seq = 9999)`,
		`delete from events where issue_key = 'HIDDEN-1' and seq = 9999`,
		`delete from comments where id = ` + post,
	} {
		changesOneRow(statement)
	}
}

func TestNoLogLineHoldsTheWordsOfAPost(t *testing.T) {
	database := migrated(t, "release_one_rows.sql")
	run(t, database, `create function read_body_as_number() returns trigger language plpgsql as $f$ begin perform old.body::integer; return old; end $f$`)
	run(t, database, `create trigger read_body_as_number before delete on post_body_history for each row execute function read_body_as_number()`)
	words := read[string](t, database, `select body from post_body_history where comment_id is null and body ~ '[a-z]' limit 1`)
	log := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(log, nil))
	wake := make(chan struct{}, 1)
	ctx, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		messagedrop.Run(ctx, database, commit, time.Hour, wake)
	}()
	testwait.Until(t, "the failed try's line in the log", func() (string, bool) { return log.String(), strings.Contains(log.String(), "level=ERROR") })
	stop()
	testwait.Receive(t, "Run", ended)
	if got := log.String(); !strings.Contains(got, "SQLSTATE 22P02") || strings.Contains(got, words) || strings.Contains(got, "invalid input syntax") {
		t.Errorf("with %q in the row, the log has\n%s", words, got)
	}
}

func waitBehind[T any](t *testing.T, holder pgx.Tx, dropped <-chan T) {
	t.Helper()
	ctx := testwait.ReadingContext(t)
	testwait.UntilBeforeAnswer(t, "it waits behind the held lock", "the drop", dropped, func() (int, bool) {
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
}

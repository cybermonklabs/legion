package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const beforeUserThreads = 94

type userThread struct {
	kind        string
	unread      bool
	lastReplyID *string
}

func readUserThread(t *testing.T, store *Store, login, threadID string) (userThread, bool) {
	t.Helper()
	var row userThread
	err := store.Pool.QueryRow(context.Background(), `
		select kind, unread, last_reply_id::text from user_threads where login = $1 and thread_id = $2
	`, login, threadID).Scan(&row.kind, &row.unread, &row.lastReplyID)
	if err != nil {
		if err.Error() == "no rows in result set" {
			return userThread{}, false
		}
		t.Fatalf("read user_threads(%s, %s): %v", login, threadID, err)
	}
	return row, true
}

func insertReturningID(t *testing.T, store *Store, query string, args ...any) string {
	t.Helper()
	var id string
	if err := store.Pool.QueryRow(context.Background(), query, args...).Scan(&id); err != nil {
		t.Fatalf("insert: %v\n%s", err, query)
	}
	return id
}

func TestUserThreadsSeedStartsReadAndTriggersKeepEachRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeUserThreads)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name) values ('CORE', 'Core');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	comment := insertReturningID(t, store, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":" Alice "}', 'Ship it?')
		returning id::text`)
	insertReturningID(t, store, `
		insert into comments (issue_key, author, body, reply_to) values ('CORE-1', '{"kind":"session","id":"s1"}', 'On it.', $1)
		returning id::text`, comment)
	ask := insertReturningID(t, store, `
		insert into asks (issue_key, author, question, state, answer)
		values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which?', 'answered',
			jsonb_build_object('user', 'alice', 'selected', '[]'::jsonb, 'at', now() - interval '1 hour'))
		returning id::text`)
	insertReturningID(t, store, `
		insert into comments (issue_key, author, body, ask_id) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Thanks.', $1)
		returning id::text`, ask)
	message := insertReturningID(t, store, `
		insert into messages (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Status?')
		returning id::text`)
	insertReturningID(t, store, `
		insert into messages (issue_key, author, body, in_reply_to) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Green.', $1)
		returning id::text`, message)
	direct := insertReturningID(t, store, `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'Hi', 'session:s1')
		returning id::text`)
	insertReturningID(t, store, `
		insert into messages (author, body, in_reply_to, target) values ('{"kind":"session","id":"s1"}', 'Hello', $1, 'session:s1')
		returning id::text`, direct)
	file := insertReturningID(t, store, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ('s1', 'photo-png', 'photo.png', 'image', '{"kind":"session","id":"s1"}')
		returning id::text`)
	fileComment := insertReturningID(t, store, `
		insert into comments (artifact_id, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Nice.')
		returning id::text`, file)

	nameADefaultAssigneeOnEveryProject(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	for _, want := range []struct{ thread, kind string }{{comment, "comment"}, {ask, "ask"}, {message, "message"}} {
		row, ok := readUserThread(t, store, "alice", want.thread)
		if !ok || row.kind != want.kind || row.unread {
			t.Fatalf("seeded %s row = %+v (found %v), want a read %s row", want.kind, row, ok, want.kind)
		}
	}
	for _, thread := range []string{direct, fileComment} {
		if row, ok := readUserThread(t, store, "alice", thread); ok {
			t.Fatalf("thread %s has row %+v, want none", thread, row)
		}
	}

	reply := insertReturningID(t, store, `
		insert into comments (issue_key, author, body, reply_to) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Done.', $1)
		returning id::text`, comment)
	if row, _ := readUserThread(t, store, "alice", comment); !row.unread || row.lastReplyID == nil || *row.lastReplyID != reply {
		t.Fatalf("after a session reply: %+v, want unread naming %s", row, reply)
	}
	insertReturningID(t, store, `
		insert into comments (issue_key, author, body, reply_to) values ('CORE-1', '{"kind":"user","id":"ALICE\t"}', 'Thanks.', $1)
		returning id::text`, comment)
	if row, _ := readUserThread(t, store, "alice", comment); row.unread {
		t.Fatalf("after alice's own reply: %+v, want read", row)
	}
	if _, err := store.Pool.Exec(ctx, `update comments set body = 'Done, really.' where id = $1`, reply); err != nil {
		t.Fatalf("edit reply: %v", err)
	}
	if row, _ := readUserThread(t, store, "alice", comment); row.unread {
		t.Fatalf("after an edit: %+v, want still read", row)
	}
	insertReturningID(t, store, `
		insert into comments (issue_key, author, body, reply_to) values ('CORE-1', '{"kind":"session","id":"s2"}', 'Also.', $1)
		returning id::text`, comment)
	if row, _ := readUserThread(t, store, "alice", comment); !row.unread {
		t.Fatalf("after a second session reply: %+v, want unread", row)
	}

	child := insertReturningID(t, store, `
		insert into messages (issue_key, author, body, in_reply_to) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Thanks', $1)
		returning id::text`, message)
	insertReturningID(t, store, `
		insert into messages (issue_key, author, body, in_reply_to) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Also', $1)
		returning id::text`, child)
	if row, ok := readUserThread(t, store, "alice", message); !ok || !row.unread {
		t.Fatalf("message thread after a nested session reply: %+v (found %v), want unread on the root", row, ok)
	}
	if _, ok := readUserThread(t, store, "alice", child); ok {
		t.Fatalf("a nested message has a row of its own, want only the root")
	}

	insertReturningID(t, store, `
		insert into comments (issue_key, author, body, ask_id) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Follow-up.', $1)
		returning id::text`, ask)
	if row, _ := readUserThread(t, store, "alice", ask); !row.unread {
		t.Fatalf("answered ask after a session reply: %+v, want unread", row)
	}
	if _, err := store.Pool.Exec(ctx, `
		update asks set answer = jsonb_build_object('user', 'alice', 'selected', '[]'::jsonb, 'at', $2::timestamptz) where id = $1
	`, ask, databaseNow(t, store.Pool)); err != nil {
		t.Fatalf("change the answer: %v", err)
	}
	if row, _ := readUserThread(t, store, "alice", ask); row.unread {
		t.Fatalf("after alice changes her answer: %+v, want read", row)
	}
}

func TestUserThreadsSeedMergesWithRowsTheTriggerWrote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeUserThreads+1)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name) values ('CORE', 'Core');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	comment := insertReturningID(t, store, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Ship it?')
		returning id::text`)
	reply := insertReturningID(t, store, `
		insert into comments (issue_key, author, body, reply_to) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Yes.', $1)
		returning id::text`, comment)
	if row, ok := readUserThread(t, store, "alice", comment); !ok || !row.unread {
		t.Fatalf("before the seed: %+v (found %v), want the trigger's unread row", row, ok)
	}
	nameADefaultAssigneeOnEveryProject(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	row, ok := readUserThread(t, store, "alice", comment)
	if !ok || row.unread || row.lastReplyID == nil || *row.lastReplyID != reply {
		t.Fatalf("after the seed: %+v (found %v), want a read row naming %s", row, ok, reply)
	}
}

func TestUserThreadsCatchUpCountsAReplyTheSeedRaced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeUserThreads)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name) values ('CORE', 'Core');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	root := insertReturningID(t, store, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Ship it?')
		returning id::text`)
	migrateAbove(t, store, beforeUserThreads, beforeUserThreads+3)

	seed, err := migrationFiles.ReadFile("migrations/0098_user_threads_seed.up.sql")
	if err != nil {
		t.Fatalf("read the seed: %v", err)
	}
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, string(seed)); err != nil {
		t.Fatalf("run the seed: %v", err)
	}
	reply := insertReturningID(t, store, `
		insert into comments (issue_key, author, body, reply_to) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Yes.', $1)
		returning id::text`, root)
	if _, err := tx.Exec(ctx, `insert into schema_migrations (version) values ($1)`, beforeUserThreads+4); err != nil {
		t.Fatalf("record the seed: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	if row, ok := readUserThread(t, store, "alice", root); !ok || row.unread || row.lastReplyID != nil {
		t.Fatalf("after the raced seed: %+v (found %v), want the read row that missed the reply", row, ok)
	}

	nameADefaultAssigneeOnEveryProject(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	row, ok := readUserThread(t, store, "alice", root)
	if !ok || !row.unread || row.lastReplyID == nil || *row.lastReplyID != reply {
		t.Fatalf("after the catch-up: %+v (found %v), want an unread row naming %s", row, ok, reply)
	}
}

func TestUserThreadsCountAnAnswerAsAWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeUserThreads)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name) values ('CORE', 'Core');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	ask := insertReturningID(t, store, `
		insert into asks (issue_key, author, question, state, answer)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which region?', 'answered',
			jsonb_build_object('user', 'bob', 'selected', '["eu-west-1"]'::jsonb, 'at', now() - interval '1 hour'))
		returning id::text`)
	nameADefaultAssigneeOnEveryProject(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, login := range []string{"alice", "bob"} {
		if row, ok := readUserThread(t, store, login, ask); !ok || row.unread {
			t.Fatalf("%s's row after the deploy: %+v (found %v), want read", login, row, ok)
		}
	}
	if row, _ := readUserThread(t, store, "alice", ask); row.lastReplyID == nil || *row.lastReplyID != ask {
		t.Fatalf("alice's row after the deploy: %+v, want it to name the answer (the ask)", row)
	}

	if _, err := store.Pool.Exec(ctx, `
		update asks set answer = jsonb_build_object('user', 'bob', 'selected', '["us-east-1"]'::jsonb, 'at', clock_timestamp())
		where id = $1
	`, ask); err != nil {
		t.Fatalf("change the answer: %v", err)
	}
	if row, _ := readUserThread(t, store, "alice", ask); !row.unread || row.lastReplyID == nil || *row.lastReplyID != ask {
		t.Fatalf("alice's row after bob's new answer: %+v, want unread naming the ask", row)
	}
	if row, _ := readUserThread(t, store, "bob", ask); row.unread {
		t.Fatalf("bob's row after his own answer: %+v, want read", row)
	}
	insertReturningID(t, store, `
		insert into comments (issue_key, author, body, ask_id) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Thanks.', $1)
		returning id::text`, ask)
	if row, _ := readUserThread(t, store, "alice", ask); row.unread {
		t.Fatalf("alice's row after her own reply: %+v, want read", row)
	}
}

func TestUserThreadsSeedStopsTheMessageWalkWhereTheTriggerDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeUserThreads)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name) values ('CORE', 'Core');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	chain := []string{insertReturningID(t, store, `
		insert into messages (issue_key, author, body) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Root')
		returning id::text`)}
	for depth := 1; depth <= 64; depth++ {
		chain = append(chain, insertReturningID(t, store, `
			insert into messages (issue_key, author, body, in_reply_to) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Deeper', $1)
			returning id::text`, chain[depth-1]))
	}
	insertReturningID(t, store, `
		insert into messages (issue_key, author, body, in_reply_to) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Deepest', $1)
		returning id::text`, chain[64])
	if err := store.migrate(ctx, migrationsThrough(t, 99)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, ok := readUserThread(t, store, "alice", chain[0]); ok {
		t.Fatalf("the seed walked past 64 steps to the root")
	}
	if _, ok := readUserThread(t, store, "alice", chain[1]); !ok {
		t.Fatalf("the seed did not stop at the root 64 steps up")
	}
	insertReturningID(t, store, `
		insert into messages (issue_key, author, body, in_reply_to) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Again', $1)
		returning id::text`, chain[64])
	var threads int
	if err := store.Pool.QueryRow(ctx, `select count(*) from user_threads where login = 'alice'`).Scan(&threads); err != nil {
		t.Fatalf("count alice's threads: %v", err)
	}
	if threads != 1 {
		t.Fatalf("alice has %d threads, want the seed's and the trigger's to be one", threads)
	}
}

func TestIssueMessageRootRepairKeepsLegacyMarksAndSerializesWithTheirWriters(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, 20261228213924)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	var base time.Time
	if err := database.Pool.QueryRow(ctx, `select date_trunc('second', now()) - interval '1 hour'`).Scan(&base); err != nil {
		t.Fatal(err)
	}
	at := func(seconds int) time.Time { return base.Add(time.Duration(seconds) * time.Second) }
	message := func(kind, author string, parent *string, seconds int) string {
		t.Helper()
		return insertReturningID(t, database, `
			insert into messages (issue_key, author, body, in_reply_to, created_at)
			values ('CORE-1', jsonb_build_object('kind', $1::text, 'id', $2::text), 'Message', $3, $4)
			returning id::text`, kind, author, parent, at(seconds))
	}
	root := message("user", "alice", nil, 0)
	alias := message("session", "s1", &root, 1)
	parent := alias
	for depth := 2; depth <= 64; depth++ {
		parent = message("session", "s1", &parent, depth)
	}
	message("user", "alice", &parent, 65)
	message("user", "bob", &parent, 66)
	message("user", "carol", &parent, 67)
	newest := message("session", "s1", &parent, 68)

	for _, want := range []struct{ login, id string }{{"alice", root}, {"alice", alias}, {"bob", alias}, {"carol", alias}} {
		if row, ok := readUserThread(t, database, want.login, want.id); !ok || row.kind != "message" {
			t.Fatalf("legacy trigger did not write %s's %s mark: %+v", want.login, want.id, row)
		}
	}
	if _, ok := readUserThread(t, database, "bob", root); ok {
		t.Fatal("Bob must enter the upgrade with only an alias mark")
	}
	if err := database.MigrateThrough(ctx, 20261229043146); err != nil {
		t.Fatalf("install the triggers that find the real root: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update user_threads
		set dismissed_at = case when login = 'alice' then $3::timestamptz else $4::timestamptz end,
		    read_through = case when login = 'alice' then $3::timestamptz else $4::timestamptz end,
		    muted = login = 'carol'
		where (login = 'alice' and thread_id = $1) or (login = 'carol' and thread_id = $2)
	`, root, alias, at(65), at(69)); err != nil {
		t.Fatalf("mark Alice's root and Carol's alias: %v", err)
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := LockOwner(ctx, holder, IssueOwner("CORE-1")); err != nil {
		t.Fatal(err)
	}
	migrationCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	database.locking.Timeout = 10 * time.Second
	result := make(chan error, 1)
	go func() { result <- database.Migrate(migrationCtx) }()
	waited := testwait.Until(t, "the repair to wait for the issue owner", func() (bool, bool) {
		select {
		case err := <-result:
			t.Errorf("repair finished without waiting for the issue owner: %v", err)
			return false, true
		default:
		}
		var blocked bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_locks where locktype = 'advisory' and not granted
			  and $1::int = any(pg_blocking_pids(pid)))
		`, holder.Conn().PgConn().PID()).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	marked, err := holder.Exec(ctx, `
		update user_threads set read_through = $2, dismissed_at = $2 where login = 'bob' and thread_id = $1
	`, alias, at(70))
	if err != nil || marked.RowsAffected() != 1 {
		t.Fatalf("the held writer did not dismiss Bob's legacy alias: %s, %v", marked, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if waited {
		if err := testwait.Receive(t, "the root repair after the issue owner commits", result); err != nil {
			t.Fatalf("the root repair failed: %v", err)
		}
	}

	type mark struct {
		reply         string
		read          time.Time
		dismissed     *time.Time
		version       int64
		unread, muted bool
	}
	readMark := func(login string) mark {
		t.Helper()
		var got mark
		var count int
		err := database.Pool.QueryRow(ctx, `
			select last_reply_id::text, read_through, dismissed_at, version, unread, muted,
				(select count(*) from user_threads where login = $1 and issue_key = 'CORE-1' and kind = 'message')
			from user_threads where login = $1 and thread_id = $2 and issue_key = 'CORE-1' and project_key = 'CORE'
		`, login, root).Scan(&got.reply, &got.read, &got.dismissed, &got.version, &got.unread, &got.muted, &count)
		if err != nil || count != 1 {
			t.Fatalf("%s must have one mark on the real root %s: count=%d, err=%v", login, root, count, err)
		}
		return got
	}
	if alice := readMark("alice"); alice.reply != newest || !alice.read.Equal(at(65)) || alice.dismissed != nil ||
		alice.version != 65 || !alice.unread || alice.muted {
		t.Errorf("the newer branch reply should reopen Alice's merged mark at version 65: %+v", alice)
	}
	if bob := readMark("bob"); bob.reply != newest || !bob.read.Equal(at(70)) || bob.dismissed == nil ||
		!bob.dismissed.Equal(at(70)) || bob.version != 2 || bob.unread || bob.muted {
		t.Errorf("the move must keep Bob's alias-only version and dismissal committed under the owner lock: %+v", bob)
	}
	if carol := readMark("carol"); carol.reply != newest || !carol.read.Equal(at(69)) || carol.dismissed == nil ||
		!carol.dismissed.Equal(at(69)) || carol.version != 1 || carol.unread || !carol.muted {
		t.Errorf("the move must keep Carol's mute and its dismissal: %+v", carol)
	}

	later := message("session", "s1", &newest, 71)
	if bob := readMark("bob"); bob.reply != later || bob.dismissed != nil || !bob.unread || bob.version != 3 {
		t.Errorf("the next deep message should clear Bob's ordinary dismissal: %+v", bob)
	}
	if carol := readMark("carol"); carol.reply != later || carol.dismissed == nil || !carol.dismissed.Equal(at(69)) ||
		!carol.read.Equal(at(71)) || carol.unread || !carol.muted || carol.version != 2 {
		t.Errorf("the next deep message should leave Carol's muted thread dismissed and read: %+v", carol)
	}
}

func TestIssueMessageTriggerUpgradeRefusesAnOpenLegacyInsert(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const upgrade = 20261229043145
	database := openMigratedTestStore(t, upgrade-1)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'Open write', 'session:s1')
	`); err != nil {
		t.Fatal(err)
	}
	var holdsMarks bool
	if err := writer.QueryRow(ctx, `
		select exists (select 1 from pg_locks where pid = pg_backend_pid()
			and relation = 'user_threads'::regclass and granted)
	`).Scan(&holdsMarks); err != nil || holdsMarks {
		t.Fatalf("the legacy insert must hold the message table independently of the mark table: holds marks=%t, err=%v", holdsMarks, err)
	}
	attempt, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Rollback(ctx)
	for _, migration := range shippedMigrations(t) {
		if migration.Version != upgrade {
			continue
		}
		err := database.locking.Exec(ctx, attempt, migration, database.Pool.Config().BeforeConnect)
		if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			t.Fatalf("the trigger installation returned %v while the old message insert was open, want lock not available", err)
		}
		return
	}
	t.Fatal("the issue-message trigger installation is absent from the migration set")
}

// TestIssueMessageRootSearchEndsOnALoopAndMarksNoRoot holds inbox_message_root, whose walk up
// in_reply_to has no depth limit, to an end on a loop of replies, which the foreign key on
// in_reply_to allows once an update closes it. A message written into the loop and a run of the
// repair migration each end under a short statement limit and mark no thread root.
func TestIssueMessageRootSearchEndsOnALoopAndMarksNoRoot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repair = 20261229043147
	database := openMigratedTestStore(t, repair-1)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	message := func(parent *string) string {
		t.Helper()
		return insertReturningID(t, database, `
			insert into messages (issue_key, author, body, in_reply_to) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Message', $1)
			returning id::text`, parent)
	}
	first := message(nil)
	second := message(&first)
	if _, err := database.Pool.Exec(ctx, `update messages set in_reply_to = $2 where id = $1`, first, second); err != nil {
		t.Fatalf("close the loop of replies: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through)
		values ('alice', $1, 'message', 'CORE', 'CORE-1', now())
	`, second); err != nil {
		t.Fatalf("seed a legacy mark under a message of the loop: %v", err)
	}
	marks := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select login || ' ' || thread_id::text from user_threads where issue_key = 'CORE-1' order by 1`)
		if err != nil {
			t.Fatalf("read the issue's marks: %v", err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the issue's marks: %v", err)
		}
		return held
	}
	before := marks()
	bounded := func(what, statement string, arguments ...any) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `set local statement_timeout = '3s'`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, statement, arguments...); err != nil {
			t.Errorf("%s on a loop of replies: %v", what, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			t.Errorf("commit %s: %v", what, err)
		}
	}
	bounded("a reply written into the loop", `
		insert into messages (issue_key, author, body, in_reply_to) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Into the loop', $1)
	`, first)
	ran := false
	for _, migration := range shippedMigrations(t) {
		if migration.Version == repair {
			bounded("the repair migration", migration.SQL)
			ran = true
		}
	}
	if !ran {
		t.Fatalf("migration %d is absent from the migration set", repair)
	}
	if after := marks(); !slices.Equal(after, before) {
		t.Errorf("the issue's marks after the reply and the repair = %v, want the legacy mark alone, %v", after, before)
	}
}

package store

import (
	"context"
	"testing"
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
	finishFixture := storeOrphanPhase(t, "fixture")
	store := openMigratedTestStore(t, beforeUserThreads)
	finishFixture()
	finishSeed := storeOrphanPhase(t, "seed")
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

	finishSeed()
	finishPrepare := storeOrphanPhase(t, "prepare")
	nameADefaultAssigneeOnEveryProject(t, store)
	finishPrepare()
	finishReplay := storeOrphanPhase(t, "replay")
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	finishReplay()
	defer storeOrphanPhase(t, "assertions")()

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

// TestUserThreadsCountAnAnswerAsAWrite stores an answered ask before the user threads. Once the database is migrated
// to the head, the asker's and the answerer's rows are read and the asker's row names the ask; a new answer makes the
// asker's row unread, and the asker's own reply makes it read again.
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

// TestUserThreadsSeedStopsTheMessageWalkWhereTheTriggerDoes stores a root message, a chain of 64 replies below it and
// alice's reply to the last of them before the user threads. Once the database is migrated to the head, alice's
// seeded row is the message 64 steps up from her reply, where the trigger's walk stops too, and not the root; the
// trigger's row of her later reply there is the same row.
func TestUserThreadsSeedStopsTheMessageWalkWhereTheTriggerDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	finishFixture := storeOrphanPhase(t, "fixture")
	store := openMigratedTestStore(t, beforeUserThreads)
	finishFixture()
	finishSeed := storeOrphanPhase(t, "seed")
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
	finishSeed()
	finishPrepare := storeOrphanPhase(t, "prepare")
	nameADefaultAssigneeOnEveryProject(t, store)
	finishPrepare()
	finishReplay := storeOrphanPhase(t, "replay")
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	finishReplay()
	defer storeOrphanPhase(t, "assertions")()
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

func TestAReplyPassesOverARowWithoutAPart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openTestStore(t)
	if _, err := store.Pool.Exec(ctx, `
		alter table user_threads alter column read_through drop not null;
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	root := insertReturningID(t, store, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Ship it?')
		returning id::text`)
	if _, err := store.Pool.Exec(ctx, `
		insert into user_threads (login, thread_id, kind, project_key, issue_key) values ('bob', $1, 'comment', 'CORE', 'CORE-1')
	`, root); err != nil {
		t.Fatalf("plant bob's row without a part: %v", err)
	}
	reply := func(author string) string {
		t.Helper()
		return insertReturningID(t, store, `
			insert into comments (issue_key, author, body, reply_to) values ('CORE-1', $2, 'On it.', $1) returning id::text
		`, root, author)
	}
	bobs := func() string {
		t.Helper()
		var row string
		if err := store.Pool.QueryRow(ctx, `select to_jsonb(u)::text from user_threads u where login = 'bob' and thread_id = $1`, root).Scan(&row); err != nil {
			t.Fatalf("read bob's row: %v", err)
		}
		return row
	}

	planted := bobs()
	reply(`{"kind":"session","id":"s1"}`)
	if row := bobs(); row != planted {
		t.Errorf("after a session's reply, bob's row without a part is %s, want it as it was: %s", row, planted)
	}
	if row, _ := readUserThread(t, store, "alice", root); !row.unread {
		t.Errorf("after a session's reply: alice's row %+v, want it unread", row)
	}

	own := reply(`{"kind":"user","id":"bob"}`)
	var readThroughOwn, unread bool
	if err := store.Pool.QueryRow(ctx, `
		select u.read_through is not distinct from c.created_at, u.unread
		from user_threads u join comments c on c.id = $2 where u.login = 'bob' and u.thread_id = $1
	`, root, own).Scan(&readThroughOwn, &unread); err != nil {
		t.Fatalf("read bob's row after his own reply: %v", err)
	}
	if !readThroughOwn || unread {
		t.Errorf("after bob's own reply his row is %s, want it read through that reply and not unread", bobs())
	}

	last := reply(`{"kind":"session","id":"s1"}`)
	if row, _ := readUserThread(t, store, "bob", root); !row.unread || row.lastReplyID == nil || *row.lastReplyID != last {
		t.Errorf("after the reply that follows bob's own: %+v, want it unread naming %s", row, last)
	}
}

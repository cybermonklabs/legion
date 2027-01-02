package store

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// A direct conversation whose root is a comment comes back to the Inbox of each person who
// dismissed it when its session replies, as one whose root is a message does
// (user_agent_thread_dismissed_clear): while no project is private, the session's reply deletes
// every mark of its root in the reply's own transaction, wherever in the thread it replies. The
// mark of a limited member stays and names the reply, since only a read can tell whether they may
// read it. A reply by the person, the root's own insert, and a session's reply in another
// conversation leave the marks where they are.
func TestASessionsReplyClearsItsDirectThreadsDismissal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	facts.LoadHandWrittenRows(t, store.Pool)
	const (
		alice   = `{"kind":"user","id":"alice"}`
		session = `{"kind":"session","id":"sess-1"}`
	)
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	dismiss := func(root string, logins ...string) {
		t.Helper()
		for _, login := range logins {
			exec("dismiss "+root+" for "+login, `insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at)
				values ($1, $2, now()) on conflict do nothing`, root, login)
		}
	}
	dismissed := func(root string) []string {
		t.Helper()
		rows, err := store.Pool.Query(ctx, `select login from user_agent_comment_thread_dismissed where comment_id = $1 order by login`, root)
		if err != nil {
			t.Fatalf("read the marks of %s: %v", root, err)
		}
		defer rows.Close()
		var logins []string
		for rows.Next() {
			var login string
			if err := rows.Scan(&login); err != nil {
				t.Fatalf("read a mark of %s: %v", root, err)
			}
			logins = append(logins, login)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the marks of %s: %v", root, err)
		}
		return logins
	}
	post := func(what, id, author string, replyTo *string) {
		t.Helper()
		exec(what, `insert into comments (id, direct_session_id, author, body, reply_to, answers) values ($1, 'sess-1', $2, $3, $4, $4)`,
			id, author, what, replyTo)
	}

	exec("limit carol", `insert into people (email, member_kind) values ('alice', 'full'), ('carol', 'restricted')`)
	root, other := uuid.NewString(), uuid.NewString()
	post("alice's direct post", root, alice, nil)
	post("alice's other direct post", other, alice, nil)
	dismiss(root, "alice", "bob")
	dismiss(other, "alice")

	personReply := uuid.NewString()
	for _, step := range []struct {
		name       string
		write      func()
		root, rest []string
	}{
		{"the session's own root post", func() { post("the session's root post", uuid.NewString(), session, nil) },
			[]string{"alice", "bob"}, []string{"alice"}},
		{"alice's reply", func() { post("alice's reply", personReply, alice, &root) },
			[]string{"alice", "bob"}, []string{"alice"}},
		{"the session's reply", func() { post("the session's reply", uuid.NewString(), session, &root) },
			nil, []string{"alice"}},
		{"the session's reply under alice's reply, after alice dismissed the thread again", func() {
			dismiss(root, "alice")
			post("the session's nested reply", uuid.NewString(), session, &personReply)
		}, nil, []string{"alice"}},
	} {
		step.write()
		if got := dismissed(root); !slices.Equal(got, step.root) {
			t.Errorf("after %s the thread is dismissed for %v, want %v", step.name, got, step.root)
		}
		if got := dismissed(other); !slices.Equal(got, step.rest) {
			t.Errorf("after %s the other thread is dismissed for %v, want %v", step.name, got, step.rest)
		}
	}

	dismiss(other, "bob", "carol")
	replies := []string{uuid.NewString(), uuid.NewString()}
	for _, reply := range replies {
		post("the session's reply to a limited member", reply, session, &other)
	}
	if got := dismissed(other); !slices.Equal(got, []string{"carol"}) {
		t.Errorf("after two replies the thread is dismissed for %v, want carol, a limited member", got)
	}
	for _, mark := range []string{
		`user_agent_comment_thread_dismissed where comment_id = $1 and login = 'carol'`,
		`user_threads where thread_id = $1 and login = 'carol' and dismissed_at is not null`,
	} {
		var uncovered []string
		if err := store.Pool.QueryRow(ctx, `select uncovered::text[] from `+mark, other).Scan(&uncovered); err != nil {
			t.Fatalf("read the mark of a limited member from %s: %v", mark, err)
		}
		if !slices.Equal(uncovered, replies) {
			t.Errorf("the mark of a limited member in %s leaves out %v, want the two replies %v", mark, uncovered, replies)
		}
	}
}

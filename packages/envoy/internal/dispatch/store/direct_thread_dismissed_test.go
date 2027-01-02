package store

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// A direct conversation whose root is a comment comes back to the Inbox of each person who
// dismissed it when its session replies: while no project is private, the session's reply ends every
// dismissal of its root in the reply's own transaction, wherever in the thread it replies. The
// dismissal of a limited member stays and leaves the reply out, since only a read can tell whether
// they may read it. A reply by the person, the root's own insert, and a session's reply in another
// conversation leave the dismissals as they are.
func TestASessionsReplyClearsItsDirectThreadsDismissal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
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
			exec("dismiss "+root+" for "+login, `insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
				select $2, id, 'comment', direct_session_id, created_at, now() from comments where id = $1
				on conflict (login, thread_id) do update set dismissed_at = excluded.dismissed_at`, root, login)
		}
	}
	dismissed := func(root string) []string {
		t.Helper()
		rows, err := store.Pool.Query(ctx, `select login from user_threads where thread_id = $1 and dismissed_at is not null order by login`, root)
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
	var uncovered []string
	if err := store.Pool.QueryRow(ctx, `select uncovered::text[] from user_threads where thread_id = $1 and login = 'carol'`, other).Scan(&uncovered); err != nil {
		t.Fatalf("read the dismissal of a limited member: %v", err)
	}
	if !slices.Equal(uncovered, replies) {
		t.Errorf("the dismissal of a limited member leaves out %v, want the two replies %v", uncovered, replies)
	}
}

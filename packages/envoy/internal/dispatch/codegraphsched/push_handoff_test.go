package codegraphsched

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// dueListener holds a connection that listens on DueChannel, as the role's own listener does.
type dueListener struct {
	t    *testing.T
	conn *pgx.Conn
}

func listenDue(t *testing.T, f *fixture) *dueListener {
	t.Helper()
	pool, ok := f.db.(interface {
		Listener(context.Context) (*pgx.Conn, error)
	})
	if !ok {
		t.Fatalf("the fixture database %T opens no listener connection", f.db)
	}
	conn, err := pool.Listener(f.ctx)
	requireOK(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	_, err = conn.Exec(f.ctx, "listen "+DueChannel)
	requireOK(t, err)
	return &dueListener{t: t, conn: conn}
}

// heard reports whether a notification on DueChannel arrives within wait.
func (l *dueListener) heard(wait time.Duration) bool {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(l.t.Context(), wait)
	defer cancel()
	notification, err := l.conn.WaitForNotification(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	requireOK(l.t, err)
	return notification.Channel == DueChannel
}

func (f *fixture) dueVersions() map[string]int64 {
	f.t.Helper()
	rows, err := f.db.Query(f.ctx, `select chain_id::text, due_version from codegraph_chains order by chain_id`)
	requireOK(f.t, err)
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct {
		id  string
		due int64
	}, error) {
		var v struct {
			id  string
			due int64
		}
		return v, row.Scan(&v.id, &v.due)
	})
	requireOK(f.t, err)
	out := make(map[string]int64, len(versions))
	for _, v := range versions {
		out[v.id] = v.due
	}
	if len(out) == 0 {
		f.t.Fatal("the fixture holds no chain: an empty population proves nothing")
	}
	return out
}

func (f *fixture) recordedPush(test bool, repositoryID int64) (string, *time.Time) {
	f.t.Helper()
	var commit *string
	var at *time.Time
	requireOK(f.t, f.db.QueryRow(f.ctx, `select pushed_commit, pushed_at from codegraph_sources where test = $1 and repository_id = $2`,
		test, repositoryID).Scan(&commit, &at))
	if commit == nil {
		return "", at
	}
	return *commit, at
}

func requireEachMarkedOnce(t *testing.T, before, after map[string]int64, event string) {
	t.Helper()
	for chain, due := range before {
		if after[chain] != due+1 {
			t.Fatalf("%s: chain %s due version %d -> %d, want one more", event, chain, due, after[chain])
		}
	}
}

// A push event of a source's default branch marks each chain of the source due, records the
// event's after commit and push time on the source for lag and alerts, and wakes the role, all in
// one transaction (ruling 213 items 1 and 3). A redelivery or an event out of order marks the
// chains due again and replaces no recorded push: only a later push time, or an equal push time
// whose before commit is the recorded commit, replaces it.
//
// Fails where the hand-off records no event (the old MarkDue: the recorded push stays empty) or
// sends no notification (the listener hears nothing after the commit).
func TestPushHandOffMarksDueRecordsTheEventAndWakesTheRoleInOneTransaction(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	listener := listenDue(t, f)
	pushedAt := f.now.Add(-time.Minute).Truncate(time.Second)
	push := Push{Repo: testRepo, Branch: "main", RepositoryID: testRepositoryID, Before: commitA, After: commitB, PushedAt: pushedAt}

	before := f.dueVersions()
	tx, err := f.db.BeginTx(f.ctx, pgx.TxOptions{})
	requireOK(t, err)
	count, err := NewAdminTx(tx, f.clock).Pushed(f.ctx, push)
	requireOK(t, err)
	if count != 1 {
		t.Fatalf("the hand-off inside a transaction marked %d chains, want 1", count)
	}
	requireOK(t, tx.Rollback(f.ctx))
	if after := f.dueVersions(); after[f.onlyChain()] != before[f.onlyChain()] {
		t.Fatalf("a rolled-back hand-off left the due mark %d -> %d", before[f.onlyChain()], after[f.onlyChain()])
	}
	if commit, at := f.recordedPush(true, testRepositoryID); commit != "" || at != nil {
		t.Fatalf("a rolled-back hand-off left the recorded push %q at %v", commit, at)
	}
	if listener.heard(300 * time.Millisecond) {
		t.Fatal("a rolled-back hand-off woke the role")
	}

	count, err = f.admin.Pushed(f.ctx, push)
	requireOK(t, err)
	if count != 1 {
		t.Fatalf("the hand-off marked %d chains, want 1", count)
	}
	marked := f.dueVersions()
	requireEachMarkedOnce(t, before, marked, "first delivery")
	if commit, at := f.recordedPush(true, testRepositoryID); commit != commitB || at == nil || !at.Equal(pushedAt) {
		t.Fatalf("recorded push = %q at %v, want %s at %v", commit, at, commitB, pushedAt)
	}
	if !listener.heard(5 * time.Second) {
		t.Fatal("the committed hand-off sent no notification on " + DueChannel)
	}

	for _, event := range []struct {
		name       string
		push       Push
		wantCommit string
		wantAt     time.Time
	}{
		{"redelivery", push, commitB, pushedAt},
		{"an older event out of order", Push{Repo: testRepo, Branch: "main", RepositoryID: testRepositoryID, Before: commitC, After: commitC, PushedAt: pushedAt.Add(-time.Second)}, commitB, pushedAt},
		{"an equal push time from another commit", Push{Repo: testRepo, Branch: "main", RepositoryID: testRepositoryID, Before: commitC, After: commitD, PushedAt: pushedAt}, commitB, pushedAt},
		{"an equal push time that follows the recorded commit", Push{Repo: testRepo, Branch: "main", RepositoryID: testRepositoryID, Before: commitB, After: commitE, PushedAt: pushedAt}, commitE, pushedAt},
		{"a later push", Push{Repo: testRepo, Branch: "main", RepositoryID: testRepositoryID, Before: commitF, After: commitF, PushedAt: pushedAt.Add(time.Second)}, commitF, pushedAt.Add(time.Second)},
	} {
		previous := f.dueVersions()
		count, err := f.admin.Pushed(f.ctx, event.push)
		requireOK(t, err)
		if count != 1 {
			t.Fatalf("%s marked %d chains, want 1", event.name, count)
		}
		requireEachMarkedOnce(t, previous, f.dueVersions(), event.name)
		if commit, at := f.recordedPush(true, testRepositoryID); commit != event.wantCommit || at == nil || !at.Equal(event.wantAt) {
			t.Fatalf("%s: recorded push = %q at %v, want %s at %v", event.name, commit, at, event.wantCommit, event.wantAt)
		}
		if !listener.heard(5 * time.Second) {
			t.Fatalf("%s sent no notification on %s", event.name, DueChannel)
		}
	}
}

func (f *fixture) onlyChain() string {
	f.t.Helper()
	versions := f.dueVersions()
	if len(versions) != 1 {
		f.t.Fatalf("the fixture holds %d chains, want 1", len(versions))
	}
	for chain := range versions {
		return chain
	}
	return ""
}

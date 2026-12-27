package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

type testOwners struct {
	project, issueA, issueB, document Owner
}

func (o testOwners) all() []Owner { return []Owner{o.project, o.issueA, o.issueB, o.document} }

func openOwnerLockStore(t *testing.T) (*Store, testOwners) {
	t.Helper()
	s := openMigratedTestStore(t, latestVersion)
	ctx := t.Context()
	if _, err := s.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FLT', 'Fleet', 'alice@example.com');
		insert into issues (key, number, project_key, rank, title, created_by) values
			('FLT-1', 1, 'FLT', 'a', 'One', '{}'), ('FLT-2', 2, 'FLT', 'b', 'Two', '{}')`); err != nil {
		t.Fatalf("seed the owners: %v", err)
	}
	var document string
	if err := s.Pool.QueryRow(ctx, `
		insert into artifacts (created_by, kind, name, slug, project_key)
		values ('{}', 'doc', 'Notes', 'notes', 'FLT') returning id::text`).Scan(&document); err != nil {
		t.Fatalf("seed the project document: %v", err)
	}
	return s, testOwners{
		project:  ProjectOwner("FLT"),
		issueA:   IssueOwner("FLT-1"),
		issueB:   IssueOwner("FLT-2"),
		document: ArtifactOwner(document),
	}
}

func ownerRowTable(owner Owner) (table, column string) {
	switch owner.Kind {
	case OwnerArtifact:
		return "artifacts", "id"
	case OwnerIssue:
		return "issues", "key"
	}
	return "projects", "key"
}

func ownerRowHeld(t *testing.T, s *Store, owner Owner) bool {
	t.Helper()
	table, column := ownerRowTable(owner)
	_, err := s.Pool.Exec(t.Context(),
		`select 1 from `+table+` where `+column+`::text = $1 for no key update nowait`, owner.Key)
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return false
	case errors.As(err, &pgErr) && pgErr.Code == "55P03":
		return true
	}
	t.Fatalf("probe the row of %s: %v", owner.LockKey(), err)
	return false
}

func holdOwnerRow(t *testing.T, s *Store, owner Owner) pgx.Tx {
	t.Helper()
	ctx := t.Context()
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	table, column := ownerRowTable(owner)
	if _, err := holder.Exec(ctx, `select 1 from `+table+` where `+column+`::text = $1 for no key update`, owner.Key); err != nil {
		t.Fatalf("hold the row of %s: %v", owner.LockKey(), err)
	}
	return holder
}

func TestTheOwnerLockDoesNotTakeTheOwnerRow(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	ctx := t.Context()
	for _, lock := range []struct {
		name   string
		owners []Owner
		lock   func(tx pgx.Tx) error
	}{
		{"LockOwner", []Owner{owners.issueA}, func(tx pgx.Tx) error { return LockOwner(ctx, tx, owners.issueA) }},
		{"LockOwners", owners.all(), func(tx pgx.Tx) error { return LockOwners(ctx, tx, owners.all()...) }},
		{"LockOwnerAndRead", []Owner{owners.issueA}, func(tx pgx.Tx) error {
			var title string
			return LockOwnerAndRead(ctx, tx, owners.issueA, `select title from issues where key = $1`, []any{owners.issueA.Key}, &title)
		}},
		{"LockOwnersAndRead", []Owner{owners.issueB, owners.project}, func(tx pgx.Tx) error {
			var title string
			return LockOwnersAndRead(ctx, tx, []Owner{owners.issueB, owners.project}, `select title from issues where key = $1`, []any{owners.issueB.Key}, &title)
		}},
		{"LockOwnersShared", []Owner{owners.document, owners.issueA}, func(tx pgx.Tx) error {
			return LockOwnersShared(ctx, tx, owners.document, owners.issueA)
		}},
		{"TryLockOwners", []Owner{owners.issueB, owners.document}, func(tx pgx.Tx) error {
			taken, err := TryLockOwners(ctx, tx, owners.issueB, owners.document)
			if err == nil && len(taken) != 2 {
				err = fmt.Errorf("took %v, want both owners", lockKeys(taken))
			}
			return err
		}},
	} {
		t.Run(lock.name, func(t *testing.T) {
			tx, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := lock.lock(tx); err != nil {
				t.Fatal(err)
			}
			for _, owner := range owners.all() {
				if ownerRowHeld(t, s, owner) {
					t.Errorf("%s of %v holds the row of %s, want no row lock", lock.name, lockKeys(lock.owners), owner.LockKey())
				}
			}
		})
	}
}

func TestTheReadTheOwnerLockGuardsDoesNotWaitOnTheOwnerRow(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	ctx := t.Context()
	holder := holdOwnerRow(t, s, owners.issueA)
	if _, err := holder.Exec(ctx, `update issues set title = 'Uncommitted title' where key = $1`, owners.issueA.Key); err != nil {
		t.Fatal(err)
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local lock_timeout = '1ms'`); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := LockOwnerAndRead(ctx, tx, owners.issueA, `select title from issues where key = $1`, []any{owners.issueA.Key}, &title); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if title != "One" {
		t.Errorf("the guarded read answered %q, want One", title)
	}
}

func TestTryLockOwnersDoesNotSkipAnOwnerWhoseRowIsHeld(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	ctx := t.Context()
	holdOwnerRow(t, s, owners.issueA)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	taken, err := TryLockOwners(ctx, tx, owners.issueA, owners.issueB, owners.document)
	if err != nil {
		t.Fatal(err)
	}
	want := []Owner{owners.issueA, owners.issueB, owners.document}
	if !slices.Equal(taken, want) {
		t.Errorf("TryLockOwners took %v, want %v", lockKeys(taken), lockKeys(want))
	}
	for _, owner := range []Owner{owners.issueB, owners.document} {
		if ownerRowHeld(t, s, owner) {
			t.Errorf("the row of %s is held, want it unlocked", owner.LockKey())
		}
	}
}

// Every writer of an owner waits behind its lock, so a new connection that took the lock first would
// make them all wait while it makes its ten tables.
func TestANewConnectionMakesItsKeptValueTablesBeforeItWaitsForAnOwnersLock(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	ctx := testwait.Context(t)
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := LockOwner(ctx, holder, owners.issueA); err != nil {
		t.Fatal(err)
	}
	for _, level := range []struct {
		name string
		take func(ctx context.Context, tx pgx.Tx) error
	}{
		{"exclusive", func(ctx context.Context, tx pgx.Tx) error { return LockOwner(ctx, tx, owners.issueA) }},
		{"shared", func(ctx context.Context, tx pgx.Tx) error { return LockOwnersShared(ctx, tx, owners.issueA) }},
		{"queued with the write", func(ctx context.Context, tx pgx.Tx) error {
			return RunWrite(ctx, tx, func(b *WriteBatch) error {
				QueueLockOwner(b, owners.issueA)
				return nil
			})
		}},
		{"without waiting", func(ctx context.Context, tx pgx.Tx) error {
			taken, err := TryLockOwners(ctx, tx, owners.issueA)
			if err == nil && len(taken) != 0 {
				err = fmt.Errorf("took %v, which another transaction holds", lockKeys(taken))
			}
			return err
		}},
	} {
		t.Run(level.name, func(t *testing.T) {
			conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			waiting, stop := context.WithCancel(ctx)
			answered := make(chan error, 1)
			defer func() {
				stop()
				<-answered
				_ = conn.Close(context.Background())
			}()
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			pid := conn.PgConn().PID()
			go func() {
				defer close(answered)
				answered <- level.take(waiting, tx)
			}()
			type reading struct {
				Waits bool
				Made  int
			}
			read := testwait.Until(t, "the new connection to wait for the owner's lock, or its call to answer", func() (reading, bool) {
				done := false
				select {
				case err := <-answered:
					if err != nil {
						t.Fatal(err)
					}
					done = true
				default:
				}
				var now reading
				if err := s.Pool.QueryRow(ctx, `
					select coalesce(bool_or(locktype = 'advisory' and not granted), false),
						count(*) filter (where locktype = 'relation' and mode = 'AccessExclusiveLock' and granted)
					from pg_locks where pid = $1`, pid).Scan(&now.Waits, &now.Made); err != nil {
					t.Fatal(err)
				}
				return now, done || now.Waits
			})
			if read.Made < 10 {
				t.Errorf("the connection holds %d relations it made (waiting for the lock: %t), want its ten tables made first", read.Made, read.Waits)
			}
		})
	}
}

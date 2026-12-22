package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// ownerRowHeld probes the owner row from a separate session without waiting.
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

// No read-phase owner lock takes an owner row, and neither a guarded read nor a try waits for one.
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

// ownerLockHeldElsewhere reports whether a session other than the test's holds owner's lock: a
// try of it on the pool, outside a transaction, which lets go of what it takes at its statement's end.
func ownerLockHeldElsewhere(t *testing.T, s *Store, owner Owner) bool {
	t.Helper()
	taken, err := TryLockOwners(t.Context(), s.Pool, owner)
	if err != nil {
		t.Fatalf("try the lock of %s: %v", owner.LockKey(), err)
	}
	return len(taken) == 0
}

// Each take of an owner lock reports once to the observer its context carries, with the lock held
// by then, and a try that takes no lock reports nothing.
func TestAnOwnerLockTakeReportsToItsContextsObserverOnceTheLockIsHeld(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	for _, take := range []struct {
		name string
		// held is an owner whose lock the take holds once it reports.
		held Owner
		lock func(ctx context.Context, tx pgx.Tx) error
	}{
		{"LockOwner", owners.issueA, func(ctx context.Context, tx pgx.Tx) error { return LockOwner(ctx, tx, owners.issueA) }},
		{"LockOwners", owners.issueB, func(ctx context.Context, tx pgx.Tx) error {
			return LockOwners(ctx, tx, owners.issueB, owners.project)
		}},
		{"LockOwnerAndRead", owners.issueA, func(ctx context.Context, tx pgx.Tx) error {
			var title string
			return LockOwnerAndRead(ctx, tx, owners.issueA, `select title from issues where key = $1`, []any{owners.issueA.Key}, &title)
		}},
		{"LockOwnersAndRead", owners.document, func(ctx context.Context, tx pgx.Tx) error {
			var title string
			return LockOwnersAndRead(ctx, tx, []Owner{owners.issueB, owners.document}, `select title from issues where key = $1`, []any{owners.issueB.Key}, &title)
		}},
		{"LockOwnersShared", owners.project, func(ctx context.Context, tx pgx.Tx) error {
			return LockOwnersShared(ctx, tx, owners.project, owners.issueA)
		}},
		{"TryLockOwners", owners.document, func(ctx context.Context, tx pgx.Tx) error {
			taken, err := TryLockOwners(ctx, tx, owners.document)
			if err == nil && len(taken) != 1 {
				err = fmt.Errorf("took %v, want %s", lockKeys(taken), owners.document.LockKey())
			}
			return err
		}},
	} {
		t.Run(take.name, func(t *testing.T) {
			tx, err := s.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			var reports, heldAtReport int
			ctx := WithOwnerLockTaken(t.Context(), func() {
				reports++
				if ownerLockHeldElsewhere(t, s, take.held) {
					heldAtReport++
				}
			})
			if err := take.lock(ctx, tx); err != nil {
				t.Fatal(err)
			}
			if reports != 1 || heldAtReport != 1 {
				t.Errorf("%s reported %d takes, %d of them with the lock of %s held, want one with it held",
					take.name, reports, heldAtReport, take.held.LockKey())
			}
		})
	}
	t.Run("TryLockOwners taking none", func(t *testing.T) {
		holder, err := s.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if err := LockOwner(t.Context(), holder, owners.issueB); err != nil {
			t.Fatal(err)
		}
		tx, err := s.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		var reports int
		taken, err := TryLockOwners(WithOwnerLockTaken(t.Context(), func() { reports++ }), tx, owners.issueB)
		if err != nil {
			t.Fatal(err)
		}
		if len(taken) != 0 || reports != 0 {
			t.Errorf("a try of a lock another transaction holds took %v and reported %d takes, want none of either", lockKeys(taken), reports)
		}
	})
}

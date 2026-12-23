package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var groupTestActor = model.Actor{Kind: "user", ID: "alice"}

func createCommittedGroup(t *testing.T, ctx context.Context, pool *store.Pool, name string, sessions ...string) SessionGroup {
	t.Helper()
	group, err := CreateSessionGroup(ctx, pool, name, sessions, groupTestActor)
	if err != nil {
		t.Fatalf("CreateSessionGroup: %v", err)
	}
	return group
}

func renameAndCommit(t *testing.T, ctx context.Context, tx pgx.Tx, id, name string) SessionGroup {
	t.Helper()
	key := sessionGroupsKey()
	if _, err := tx.Exec(ctx, key.Xact, key.Args...); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("take the session groups' lock to rename the group to %q: %v", name, err)
	}
	_, queue, err := planSessionGroupUpdate(ctx, tx, id, SessionGroupUpdate{Name: &name}, groupTestActor)
	if err != nil || queue == nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("decide the rename of the group to %q: writes %t, %v", name, queue != nil, err)
	}
	renamed, err := sendSessionGroupWrite(ctx, tx, id, queue)
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("rename the group to %q: %v", name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the rename to %q: %v", name, err)
	}
	return renamed
}

// An earlier build's group write takes the group writers' lock after BEGIN, so the rename that began first can commit last.
func TestARenameThatBeganFirstAndCommittedLastHoldsTheLaterUpdatedAt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	group := createCommittedGroup(t, ctx, pool, "Crew", "s1")

	begin := func(what string) (pgx.Tx, time.Time) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", what, err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		var began time.Time
		if err := tx.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
			t.Fatalf("read when %s began: %v", what, err)
		}
		return tx, began
	}
	beganFirst, beganFirstAt := begin("the rename that begins first")
	beganSecond, beganSecondAt := begin("the rename that begins second")
	if !beganFirstAt.Before(beganSecondAt) {
		t.Fatalf("the renames' transactions began at %s and %s, not one after the other, so this test proves nothing", beganFirstAt, beganSecondAt)
	}

	committedFirst := renameAndCommit(t, ctx, beganSecond, group.ID, "Night crew")
	committedLast := renameAndCommit(t, ctx, beganFirst, group.ID, "Ship crew")

	if !committedLast.UpdatedAt.After(committedFirst.UpdatedAt) {
		t.Fatalf("the rename that committed last answered updated_at %s, not after %s, which the rename it overwrote answered (the transactions began at %s and %s)",
			committedLast.UpdatedAt, committedFirst.UpdatedAt, beganFirstAt, beganSecondAt)
	}
	stored, err := getSessionGroup(ctx, pool, group.ID)
	if err != nil {
		t.Fatalf("read the group: %v", err)
	}
	if stored.Name != "Ship crew" || !stored.UpdatedAt.Equal(committedLast.UpdatedAt) {
		t.Fatalf("the row holds %q at %s, want the last commit's %q at %s", stored.Name, stored.UpdatedAt, "Ship crew", committedLast.UpdatedAt)
	}
}

func TestEachRenameOfAGroupAheadOfTheClockHoldsALaterUpdatedAt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	group := createCommittedGroup(t, ctx, pool, "Crew", "s1")
	var ahead time.Time
	if err := pool.QueryRow(ctx, `
		update delivery_session_groups set updated_at = clock_timestamp() + interval '1 hour' where id = $1::uuid
		returning updated_at
	`, group.ID).Scan(&ahead); err != nil {
		t.Fatalf("move updated_at an hour ahead: %v", err)
	}

	for step, name := range []string{"Ship crew", "Night crew"} {
		renamed, err := UpdateSessionGroup(ctx, pool, group.ID, SessionGroupUpdate{Name: &name}, groupTestActor)
		if err != nil {
			t.Fatalf("rename the group to %q: %v", name, err)
		}
		want := ahead.Add(time.Duration(step+1) * time.Microsecond)
		if renamed.Name != name || !renamed.UpdatedAt.Equal(want) {
			t.Fatalf("rename %d answered %q at %s, want %q at %s, one microsecond past the version before it", step+1, renamed.Name, renamed.UpdatedAt, name, want)
		}
	}
}

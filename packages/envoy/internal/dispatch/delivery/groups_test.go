package delivery

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// seedTitledSession stores a merged pull request whose session is session, so the Delivery page
// shows that session, and title as the session's title.
func seedTitledSession(t *testing.T, ctx context.Context, pool *store.Pool, session, title string) {
	t.Helper()
	merged := time.Now().Add(-time.Hour)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/titles", Number: 1, Title: "work by " + session, URL: "https://github.com/acme/titles/pull/1",
		Author: "octocat", CreatedAt: &merged, MergedAt: &merged, Sessions: []string{session},
	}); err != nil {
		t.Fatalf("store a pull request of %s: %v", session, err)
	}
	if _, err := pool.Exec(ctx, `insert into session_titles (session_id, title, titled_at) values ($1, $2, now())`, session, title); err != nil {
		t.Fatalf("title %s: %v", session, err)
	}
}

// A session outside a group that takes the group's new name as its title after the write decided
// under the session groups' key, and before its transaction began, refuses the write as a title
// clash, on a create and a rename alike: titles are written without that key, so the write judges
// them inside its transaction. The title changes at the BEGIN that follows the write's read of the
// names other groups hold. Control: the write that judges titles before its transaction alone (the
// group takes the session's title; fails).
func TestATitleTakenBeforeAGroupWritesTransactionRefusesIt(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name string
		run  func(t *testing.T, ctx context.Context, traced, pool *store.Pool) (SessionGroup, error)
	}{
		{"create", func(_ *testing.T, ctx context.Context, traced, _ *store.Pool) (SessionGroup, error) {
			return CreateSessionGroup(ctx, traced, "Crew", []string{"s1"}, groupTestActor)
		}},
		{"rename", func(t *testing.T, ctx context.Context, traced, pool *store.Pool) (SessionGroup, error) {
			group := createCommittedGroup(t, ctx, pool, "Night shift", "s1")
			name := "Crew"
			return UpdateSessionGroup(ctx, traced, group.ID, SessionGroupUpdate{Name: &name}, groupTestActor)
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedTitledSession(t, ctx, pool, "s-titled", "Old title")
			gate := storetest.NewStatementGate()
			traced := storetest.Traced(t, pool, gate, nil)
			decided := false
			var retitled error
			gate.Arm(func(data pgx.TraceQueryStartData) bool {
				decided = decided || strings.Contains(data.SQL, "lower(name) = lower($1)")
				return decided && data.SQL == "begin"
			}, func(context.Context, *pgx.Conn) {
				_, retitled = pool.Exec(context.Background(), `update session_titles set title = 'Crew', titled_at = now() where session_id = 's-titled'`)
			})
			group, err := write.run(t, ctx, traced, pool)
			if retitled != nil {
				t.Fatalf("retitle s-titled before the %s's transaction: %v", write.name, retitled)
			}
			var clash *SessionGroupNameIsTitleError
			if !errors.As(err, &clash) || clash.Session != "s-titled" {
				t.Fatalf("the %s whose name s-titled took as its title before its transaction = %+v, %v; want it refused as that session's title",
					write.name, group, err)
			}
		})
	}
}

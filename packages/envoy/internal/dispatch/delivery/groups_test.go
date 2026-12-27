package delivery

import (
	"context"
	"reflect"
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
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the create: %v", err)
	}
	group, err := CreateSessionGroup(ctx, tx, name, sessions, groupTestActor)
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("CreateSessionGroup: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the create: %v", err)
	}
	return group
}

func renameAndCommit(t *testing.T, ctx context.Context, tx pgx.Tx, id, name string) SessionGroup {
	t.Helper()
	renamed, err := UpdateSessionGroup(ctx, tx, id, SessionGroupUpdate{Name: &name}, groupTestActor)
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("rename the group to %q: %v", name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the rename to %q: %v", name, err)
	}
	return renamed
}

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
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the rename to %q: %v", name, err)
		}
		renamed := renameAndCommit(t, ctx, tx, group.ID, name)
		want := ahead.Add(time.Duration(step+1) * time.Microsecond)
		if renamed.Name != name || !renamed.UpdatedAt.Equal(want) {
			t.Fatalf("rename %d answered %q at %s, want %q at %s, one microsecond past the version before it", step+1, renamed.Name, renamed.UpdatedAt, name, want)
		}
	}
}

func TestSessionGroupListFollowsItsSessionsCurrentPlacement(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{true, false} {
		for _, member := range []bool{true, false} {
			name := "nonmember"
			if member {
				name = "member"
			}
			if open {
				name += "/full"
			} else {
				name += "/limited"
			}
			t.Run(name, func(t *testing.T) {
				database := storetest.Open(t)
				ctx, pool := t.Context(), database.Pool
				const reader = "group-reader@example.com"
				if _, err := pool.Exec(ctx, `insert into session_history_complete (singleton, complete_from) values (true, '2026-01-01')
					on conflict (singleton) do update set complete_from = excluded.complete_from`); err != nil {
					t.Fatal(err)
				}
				for _, statement := range []string{
					`insert into people (email, member_kind) values ($1, 'full')`,
					`insert into projects (key, name, default_assignee, owner, visibility) values
						('GROUPPUB', 'Visible group work', $1, $1, 'public'), ('GROUPPRIV', 'Hidden group work', $1, $1, 'private')`,
				} {
					if _, err := pool.Exec(ctx, statement, reader); err != nil {
						t.Fatal(err)
					}
				}
				for _, use := range []store.SessionUse{
					{Session: "steady", Person: reader, Project: "GROUPPUB", Broker: true},
					{Session: "moving", Person: reader},
				} {
					if _, err := store.RecordSessionUse(ctx, pool, use); err != nil {
						t.Fatal(err)
					}
				}
				members := []string{"steady"}
				if member {
					members = []string{"moving", "steady"}
				}
				group := createCommittedGroup(t, ctx, pool, "Unchanged crew", members...)

				requests := storetest.Request(t, database).Pool
				as := func(sees ...string) context.Context {
					return store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{
						Person: reader, Sees: sees, Open: open,
					}), t.Name(), []store.OwnerRule{OwnerManagesSessionGroups})
				}
				outside, inside := as("GROUPPUB"), as("GROUPPUB", "GROUPPRIV")
				list := func(viewer context.Context) []SessionGroup {
					t.Helper()
					groups, err := ListSessionGroups(viewer, requests)
					if err != nil {
						t.Fatal(err)
					}
					return groups
				}
				before := list(outside)
				if len(before) != 1 || before[0].ID != group.ID || !reflect.DeepEqual(before[0].Sessions, members) {
					t.Fatalf("before the placement the reader lists %+v, want the complete group %s", before, group.ID)
				}

				settled, err := store.RecordSessionUse(ctx, pool, store.SessionUse{
					Session: "moving", Person: reader, Project: "GROUPPRIV", Broker: true,
				})
				if err != nil || !settled {
					t.Fatalf("place the session in the hidden project: settled=%t error=%v", settled, err)
				}
				want := before
				if member {
					want = []SessionGroup{}
				}
				if got := list(outside); !reflect.DeepEqual(got, want) {
					t.Errorf("a reader outside the hidden project lists %+v, want %+v", got, want)
				}
				if got := list(inside); !reflect.DeepEqual(got, before) {
					t.Errorf("a reader of every session's project lists %+v, want the unchanged group %+v", got, before)
				}
			})
		}
	}
}

func TestSessionGroupListDeniesUnsetViewerSettings(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, pool := t.Context(), database.Pool
	for _, statement := range []string{
		`insert into people (email, member_kind) values ('alice', 'full')`,
		`insert into projects (key, name, default_assignee) values ('GROUPUNSET', 'Unset viewer group', 'alice')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.RecordSessionUse(ctx, pool, store.SessionUse{
		Session: "unset-member", Person: "alice", Project: "GROUPUNSET", Broker: true,
	}); err != nil {
		t.Fatal(err)
	}
	createCommittedGroup(t, ctx, pool, "Unset crew", "unset-member")

	groups, err := ListSessionGroups(ctx, pool)
	if err != nil {
		t.Fatalf("ListSessionGroups with unset viewer settings: %v", err)
	}
	if len(groups) != 0 {
		t.Fatalf("unset viewer settings admitted %+v, want none", groups)
	}

	requests := storetest.Request(t, database).Pool
	authorized := store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{
		Person: "alice", Sees: []string{"GROUPUNSET"}, Open: true,
	}), t.Name(), []store.OwnerRule{OwnerManagesSessionGroups})
	shown, err := ListSessionGroups(authorized, requests)
	if err != nil || len(shown) != 1 || shown[0].Name != "Unset crew" {
		t.Fatalf("authorized viewer control = %+v (%v), want Unset crew", shown, err)
	}
}

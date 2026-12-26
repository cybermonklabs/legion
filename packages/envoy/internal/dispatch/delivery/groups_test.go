package delivery

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestSessionGroupNoopRechecksAdmissionAfterASourceWait(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{true, false} {
		for _, namedOnly := range []bool{false, true} {
			name := "retained-member"
			if namedOnly {
				name = "named-nonmember"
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
				for _, statement := range []string{
					`insert into people (email, member_kind) values ($1, 'full')`,
					`insert into projects (key, name, default_assignee) values
						('GROUPPUB', 'Visible group work', $1), ('GROUPPRIV', 'Hidden group work', $1)`,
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
				members := []string{"steady", "moving"}
				update := SessionGroupUpdate{Add: []string{"steady"}}
				if namedOnly {
					members = []string{"steady"}
					update.Remove = []string{"moving"}
				}
				group := createCommittedGroup(t, ctx, pool, "Unchanged crew", members...)
				gate, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer gate.Rollback(context.Background())
				if _, err := gate.Exec(ctx, `select id from agent_sessions where id = 'moving' for update`); err != nil {
					t.Fatal(err)
				}
				requests := storetest.Request(t, database).Pool
				requestCtx := store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{
					Person: reader, Sees: []string{"GROUPPUB"}, Open: open,
				}), t.Name(), []store.OwnerRule{OwnerManagesSessionGroups})
				tx, err := requests.Begin(requestCtx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				edit := goTimed(func() error {
					_, err := UpdateSessionGroup(requestCtx, tx, group.ID, update, groupTestActor)
					return errors.Join(err, tx.Rollback(context.Background()))
				})
				if answer, early := storetest.WaitForQueuedBehind(t, gate, tx.Conn().PgConn().PID(), edit); early {
					t.Fatalf("no-op answered before waiting for its held source: %v", answer.err)
				}
				storetest.WaitForStatementBehind(t, database, gate, `select id from agent_sessions
		where id = any($1::text[]) order by id for share`)
				settled, err := store.RecordSessionUse(ctx, gate, store.SessionUse{
					Session: "moving", Person: reader, Project: "GROUPPRIV", Broker: true,
				})
				if err != nil || !settled {
					t.Fatalf("place the waited-for source: settled=%t error=%v", settled, err)
				}
				if err := gate.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the no-op to refuse its newly hidden source", edit).err; !errors.Is(err, ErrSessionGroupNotFound) {
					t.Fatalf("no-op after source protection changed: %v, want ErrSessionGroupNotFound", err)
				}
				var project string
				if err := pool.QueryRow(ctx, `select project_key from agent_sessions where id = 'moving'`).Scan(&project); err != nil || project != "GROUPPRIV" {
					t.Fatalf("canonical source placement=%q error=%v, want GROUPPRIV", project, err)
				}
				if !namedOnly {
					if err := pool.QueryRow(ctx, `select project_key from delivery_session_group_members where session_id = 'moving'`).Scan(&project); err != nil || project != "GROUPPRIV" {
						t.Fatalf("member placement=%q error=%v, want GROUPPRIV", project, err)
					}
				}
				stored, err := getSessionGroup(ctx, pool, group.ID)
				if err != nil || !reflect.DeepEqual(stored, group) {
					t.Fatalf("refused no-op changed the group: got=%+v want=%+v error=%v", stored, group, err)
				}
				allowedCtx := store.WithViewer(requestCtx, store.Viewer{
					Person: reader, Sees: []string{"GROUPPUB", "GROUPPRIV"}, Open: open,
				})
				if err := pgx.BeginFunc(allowedCtx, requests, func(tx pgx.Tx) error {
					allowed, err := UpdateSessionGroup(allowedCtx, tx, group.ID, update, groupTestActor)
					if err == nil && !reflect.DeepEqual(allowed, group) {
						return errors.New("authorized no-op changed the group's metadata or membership")
					}
					return err
				}); err != nil {
					t.Fatalf("authorized no-op after source protection changed: %v", err)
				}
			})
		}
	}
}

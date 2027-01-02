//go:build testhooks

package dependencies_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const oldDependencyLock = `select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)`

func (w *writing) answersBeside(t *testing.T, database *store.Store, other uint32) (lock string) {
	t.Helper()
	testwait.Eventually(t, "the write to answer, or to wait for the other one", func() bool {
		if len(w.answer) != 0 {
			return true
		}
		var blockers []int32
		if err := database.Pool.QueryRow(context.Background(), `
			select pg_blocking_pids($1::int), coalesce((select string_agg(concat_ws(' ', locktype, relation::regclass, classid, objid, mode), ', ') from pg_locks where pid = $1::int and not granted), '')`,
			w.backend.Load()).Scan(&blockers, &lock); err != nil {
			t.Fatal(err)
		}
		return slices.Contains(blockers, int32(other)) && lock != ""
	})
	if len(w.answer) != 0 {
		return ""
	}
	return lock
}

// TestDependencyWritesOnUnrelatedTreesDoNotWaitOnEachOther holds each write at its first event and sends others beside it. The
// person who sends them has commented before: a person's first text makes their graph node, and until it commits, another text
// of theirs waits for that one row.
//
//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestDependencyWritesOnUnrelatedTreesDoNotWaitOnEachOther(t *testing.T) {
	sideBySide(t, dependencyKinds(), kindName, func(t *testing.T, rig *dependencyRig, i int, kind dependencyKind) {
		busy := kind.seed(t, rig, fmt.Sprintf("BUSY%d", i+1))
		busy.plant("beside", "")
		busy.send("a comment before the writes", busy.asPerson(http.MethodPost, "/api/v1/issues/"+busy.key("beside")+"/comments", map[string]any{"body": "Before."}))
		free := kind.seed(t, rig, fmt.Sprintf("FREE%d", i+1))
		for _, role := range []string{"moved", "above", "planned"} {
			free.plant(role, "")
		}
		first := start(t, rig.Handler, kind.request(busy), appendsEvent)
		backend := first.arrives(t)
		for _, second := range []struct {
			name    string
			request *http.Request
		}{
			{"the same write in another project", kind.request(free)},
			{"a reparent in another project", reparenting("moved", "above")(free)},
			{"a plan write in another project", planning("planned", 1, working("work", "above"))(free)},
			{"a plan write on another tree of the same project", planning("beside", 1, working("work"))(busy)},
		} {
			write := start(t, rig.Handler, second.request, nil)
			if lock := write.answersBeside(t, rig.Database, backend); lock != "" {
				t.Errorf("%s waits for a lock of the first write: %s", second.name, lock)
				first.resume()
			}
			if answer := write.answers(t); answer.Code/100 != 2 {
				t.Errorf("%s answered %d %s", second.name, answer.Code, answer.Body)
			}
		}
		if answer := first.answers(t); answer.Code/100 != 2 {
			t.Errorf("the first write answered %d %s", answer.Code, answer.Body)
		}
	})
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestNoGraphWriteHoldsTheDeploymentsDependencyLock(t *testing.T) {
	rig := newDependencyRig(t)
	blocked := kindNamed(t, "blocked_by")
	linked, planned := blocked.seed(t, rig, "LINK"), planting("planned", "needed")(t, rig, "PLAN")
	writes := []struct {
		name, tree string
		*writing
	}{
		{"the write of a blocker", linked.rootOf("issue"), start(t, rig.Handler, blocked.request(linked), appendsEvent)},
		{"the write of a plan", planned.rootOf("planned"), start(t, rig.Handler, planning("planned", 1, working("work", "needed"))(planned), appendsEvent)},
	}
	for _, write := range writes {
		if held := dependencyLocksOf(t, rig.Database, write.arrives(t)); held["the tree of "+write.tree] != "ExclusiveLock" {
			t.Errorf("%s holds %v, want the tree of %s", write.name, held, write.tree)
		}
	}
	var holders int
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*) from pg_locks
		where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())
			and classid = hashtext('dispatch-issue-dependencies-deployment')::oid and objid = 0 and objsubid = 2`).Scan(&holders); err != nil {
		t.Fatal(err)
	}
	if holders != 0 {
		t.Errorf("%d backends hold or want the deployment's dependency lock while both writes are open, want none", holders)
	}
	for _, write := range writes {
		if answer := write.answers(t); answer.Code/100 != 2 {
			t.Errorf("%s answered %d %s", write.name, answer.Code, answer.Body)
		}
	}
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestNoWriteWaitsForTheOldDependencyLock(t *testing.T) {
	rigs := sideBySide(t, dependencyKinds(), kindName, func(t *testing.T, rig *dependencyRig, i int, kind dependencyKind) {
		roles := kind.seed(t, rig, fmt.Sprintf("OLDK%d", i+1))
		hold(t, rig.Database, statement(oldDependencyLock))
		if answer := start(t, rig.Handler, kind.request(roles), nil).answers(t); answer.Code/100 != 2 {
			t.Errorf("%s answered %d %s while another session holds the old lock", kind.name, answer.Code, answer.Body)
		}
	})
	t.Run("the functions of the qualified-need rollout", func(t *testing.T) { theRolloutPassesTheOldLock(t, rigs[0].Database) })
}

func theRolloutPassesTheOldLock(t *testing.T, database *store.Store) {
	apitest.SeedExec(t, database, "a rollout that has not begun", `update qualified_need_activation set fence = null, activated_at = null`)
	serving := apitest.RegisterQualifiedNeedFixtureProcess(t, database, 25)
	const register = `
		insert into server_processes (instance, commit, dashboard_build, signing_keys,
			schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol, legion_state_intake, heartbeat_at)
		select gen_random_uuid(), 'old-lock', '', signing_keys, 24, 24, '', false, owner_lock_protocol, 1, clock_timestamp()
		from server_processes where instance = $1`
	hold(t, database, statement(oldDependencyLock))
	ctx := testwait.Context(t)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, refused := range []struct{ name, query string }{
		{"a registration at block schema 24", register},
		{"a refresh to block schema 24", `update server_processes set schema_version = 24 where instance = $1`},
	} {
		_, err := conn.Exec(ctx, refused.query, serving)
		if failure, ok := errors.AsType[*pgconn.PgError](err); !ok || failure.Code != pgerrcode.CheckViolation || !strings.Contains(failure.Message, "below the qualified-need floor 25") {
			t.Errorf("%s: %v, want the reader floor's refusal", refused.name, err)
		}
	}
	const turnFloor = `alter table public.server_processes %s trigger server_processes_qualified_need_reader_floor`
	for _, step := range []struct {
		name, query string
		args        []any
	}{
		{"turn the reader floor off", fmt.Sprintf(turnFloor, "disable"), nil},
		{"track a registration at block schema 24", register, []any{serving}},
		{"turn the reader floor on", fmt.Sprintf(turnFloor, "enable"), nil},
		{"begin the activation", `select public.begin_qualified_need_activation($1)`, []any{serving}},
		{"cancel the activation", `select public.cancel_qualified_need_activation($1)`, []any{serving}},
		{"finish an activation that does not stand", `select public.finish_qualified_need_activation($1, array[]::uuid[])`, []any{serving}},
	} {
		if _, err := conn.Exec(ctx, step.query, step.args...); err != nil {
			t.Errorf("%s while another session holds the old lock: %v", step.name, err)
		}
	}
}

//go:build testhooks

package dependencies_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func besides(t *testing.T, database *store.Store, backend uint32, what, sql string, args ...any) <-chan error {
	t.Helper()
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	pid := conn.Conn().PgConn().PID()
	answer := make(chan error, 1)
	go func() {
		defer conn.Release()
		answer <- pgx.BeginFunc(context.Background(), conn, func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), sql, args...)
			return err
		})
	}()
	testwait.Eventually(t, what+" to wait for the write", func() bool {
		if len(answer) != 0 {
			t.Fatalf("%s did not wait for the write: %v", what, <-answer)
		}
		var blockers []int32
		if err := database.Pool.QueryRow(context.Background(), `select pg_blocking_pids($1::int)`, pid).Scan(&blockers); err != nil {
			t.Fatal(err)
		}
		return slices.Contains(blockers, int32(backend))
	})
	return answer
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestEachWayIntoTheTreeLocksAndAWriteOfTheBuildBeforeWaitOnEachOther(t *testing.T) {
	rig := newDependencyRig(t)
	for i, name := range []string{
		"a create with blockers", "blocked_by", "a verified close", "a close by a state write",
		"a plan that needs an issue", "an import of a plan that needs an issue",
	} {
		t.Run(name, func(t *testing.T) {
			kind := kindNamed(t, name)
			roles := kind.seed(t, rig, fmt.Sprintf("OLD%d", i+1))
			before := hold(t, rig.Database, statement(deploymentLock))
			write := start(t, rig.Handler, kind.request(roles), appendsEvent)
			write.waitsBehind(t, rig.Database, before)
			before.release(t)
			next := besides(t, rig.Database, write.arrives(t), "a write of the build before", deploymentLock)
			if answer := write.answers(t); answer.Code/100 != 2 {
				t.Errorf("%s answered %d %s", kind.name, answer.Code, answer.Body)
			}
			if err := testwait.Receive(t, "the write of the build before", next); err != nil {
				t.Errorf("the write of the build before: %v", err)
			}
		})
	}
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestARegistrationBelowTheReaderFloorWaitsForAPlanWrite(t *testing.T) {
	rig := newDependencyRig(t)
	kind := kindNamed(t, "a plan that needs an issue")
	roles := kind.seed(t, rig, "FLOOR")
	write := start(t, rig.Handler, kind.request(roles), appendsEvent)
	registration := besides(t, rig.Database, write.arrives(t), "the registration", `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, schema_version)
		values ($1, 'earlier', '', '{K0}', 1, 24)`, uuid.NewString())
	if answer := write.answers(t); answer.Code/100 != 2 {
		t.Errorf("the plan write answered %d %s", answer.Code, answer.Body)
	}
	if err := testwait.Receive(t, "the registration", registration); err == nil || !strings.Contains(err.Error(), "block schema") {
		t.Errorf("the registration answered %v, want the refusal of the reader floor", err)
	}
}

package processes

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestEachProcessRegistersThatItLocksTheSourcesOfAGraphWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	want := func(when string, registered, without int) {
		t.Helper()
		var rows, unregistered int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from server_process_graph_source_locks where graph_source_locks = 1),
				(select count(*) from server_processes process where not exists (
					select from server_process_graph_source_locks sources
					where sources.instance = process.instance and sources.graph_source_locks = 1))`).Scan(&rows, &unregistered); err != nil {
			t.Fatalf("%s: read the registrations: %v", when, err)
		}
		if rows != registered || unregistered != without {
			t.Errorf("%s: %d registrations and %d processes without one, want %d and %d", when, rows, unregistered, registered, without)
		}
	}
	want("before any process", 0, 0)
	first := mustRegisterHolding(t, database, "c1", "K0", fake)
	second := mustRegisterHolding(t, database, "c1", "K0", clocktest.New(time.Now()))
	want("two processes of this build", 2, 0)
	requests := storetest.Request(t, database).Pool
	for _, statement := range []string{
		`insert into server_process_graph_source_locks (instance, graph_source_locks) values (gen_random_uuid(), 1)`,
		`update server_process_graph_source_locks set graph_source_locks = 1`,
		`delete from server_process_graph_source_locks`,
	} {
		var refused *pgconn.PgError
		if _, err := requests.Exec(ctx, statement); !errors.As(err, &refused) || refused.Code != pgerrcode.InsufficientPrivilege {
			t.Errorf("a request that runs %q got %v, want no right to the table", statement, err)
		}
	}

	earlier := insertEarlierBuildProcess(t, database, 0)
	want("beside a process of an earlier build", 2, 1)
	if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, earlier); err != nil {
		t.Fatal(err)
	}

	underRegistryLock(t, database, func(tx pgx.Tx) { prunedRow(t, tx, first.ID) })
	want("once one process's rows are gone", 1, 0)
	requireLiveAfterHeartbeat(t, database, first.ID, fake, "a pruned process admitted again")
	want("once that process is admitted again", 2, 0)

	if err := second.Deregister(ctx); err != nil {
		t.Fatal(err)
	}
	want("once the other process has deregistered", 1, 0)
	ageHeartbeat(t, database, first.ID, PruneAge+time.Minute)
	if _, err := prune(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	want("after a prune", 0, 0)
}

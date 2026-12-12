package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorIndexBuildLeavesNoOtherOpenTransaction(t *testing.T) {
	t.Parallel()
	testMeaningVectorIndexSession(t, false)
}

func TestMeaningVectorReindexLeavesNoOtherOpenTransaction(t *testing.T) {
	t.Parallel()
	testMeaningVectorIndexSession(t, true)
}

func testMeaningVectorIndexSession(t *testing.T, rebuild bool) {
	t.Helper()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if rebuild {
		if _, err := db.Pool.Exec(ctx, `insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
			select 'LABL','issue','LABL-' || n,'LABL-' || n,'user','test',
			       ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536)
			from generate_series(1,20) n`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `delete from meaning_vectors where project_key='LABL' and id in ('LABL-1','LABL-2')`); err != nil {
			t.Fatal(err)
		}
	}
	control, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Release()
	if _, err := control.Exec(ctx, `select pg_advisory_lock(672253561)`); err != nil {
		t.Fatal(err)
	}
	defer control.Exec(context.Background(), `select pg_advisory_unlock(672253561)`)
	tag, prefix := "CREATE INDEX", "create index concurrently%meaning_vectors%"
	if rebuild {
		tag, prefix = "REINDEX", "reindex index concurrently%meaning_vectors%"
	}
	trigger := fmt.Sprintf(`create function test_pause_vector_index() returns event_trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(672253561); end $$;
		create event trigger test_pause_vector_index on ddl_command_start when tag in ('%s') execute function test_pause_vector_index()`, tag)
	if _, err := db.Pool.Exec(ctx, trigger); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := db.BuildMeaningVectorIndexes(ctx); done <- err }()
	var builderPID int
	testwait.Eventually(t, "concurrent index operation to reach the controlled pause", func() bool {
		return db.Pool.QueryRow(ctx, `select pid from pg_stat_activity where datname=current_database()
			and pid<>pg_backend_pid() and query ilike $1 and $2 = any(pg_blocking_pids(pid))`, prefix, control.Conn().PgConn().PID()).Scan(&builderPID) == nil
	})
	otherTransactions := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname=current_database()
			and backend_type='client backend' and pid<>pg_backend_pid() and pid<>$1 and xact_start is not null`, builderPID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := control.Exec(ctx, `begin; select 1`); err != nil {
		t.Fatal(err)
	}
	if n := otherTransactions(); n == 0 {
		t.Fatal("control: the detector missed an open transaction")
	}
	if _, err := control.Exec(ctx, `rollback`); err != nil {
		t.Fatal(err)
	}
	if n := otherTransactions(); n != 0 {
		t.Fatalf("index operation held %d other open transactions", n)
	}
	if _, err := control.Exec(ctx, `select pg_advisory_unlock(672253561)`); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "index operation to complete", done); err != nil {
		t.Fatal(err)
	}
}

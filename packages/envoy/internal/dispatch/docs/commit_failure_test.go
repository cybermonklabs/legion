package docs

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

type commitFailure struct {
	database   *store.Store
	artifactID string
	holder     *pgxpool.Conn
	holderPID  uint32
	freed      sync.Once
}

func armCommitFailure(t *testing.T, database *store.Store, artifactID string) *commitFailure {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`create table if not exists failing_commit_documents (artifact_id uuid primary key)`,
		`create table if not exists failing_commit_backends (artifact_id uuid not null, pid int not null)`,
		`create or replace function fail_the_named_commit() returns trigger language plpgsql as $$
			begin
				if not exists (select 1 from failing_commit_documents where artifact_id = new.artifact_id) then
					return new;
				end if;
				perform pg_advisory_xact_lock(hashtext('commit-failure:' || new.artifact_id::text));
				if exists (select 1 from failing_commit_backends
					where artifact_id = new.artifact_id and pid = pg_backend_pid()) then
					raise exception 'the test fails this commit of document %', new.artifact_id;
				end if;
				return new;
			end $$`,
		`drop trigger if exists fail_the_named_commit on doc_updates`,
		`create constraint trigger fail_the_named_commit after insert on doc_updates
			deferrable initially deferred for each row execute function fail_the_named_commit()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("install the commit failure's trigger: %v", err)
		}
	}
	holder, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the connection that holds the commit failure's lock: %v", err)
	}
	failure := &commitFailure{database: database, artifactID: artifactID, holder: holder}
	testcleanup.Add(t, func() {
		failure.freeLock(t)
		holder.Release()
	})
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&failure.holderPID); err != nil {
		t.Fatalf("read the backend that holds the commit failure's lock: %v", err)
	}
	if _, err := holder.Exec(ctx,
		`select pg_advisory_lock_shared(hashtext('commit-failure:' || $1::text))`, artifactID); err != nil {
		t.Fatalf("hold the commit failure's lock: %v", err)
	}
	if _, err := database.Pool.Exec(ctx,
		`insert into failing_commit_documents (artifact_id) values ($1) on conflict do nothing`, artifactID); err != nil {
		t.Fatalf("arm the commit failure for the document: %v", err)
	}
	return failure
}

func (f *commitFailure) awaitWaitingCommit(t *testing.T) uint32 {
	t.Helper()
	ctx := context.Background()
	return testwait.Until(t, "a commit of the document to wait in the test's trigger", func() (uint32, bool) {
		var waiting uint32
		err := f.database.Pool.QueryRow(ctx, `
			select coalesce(min(pid), 0) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid))
		`, f.holderPID).Scan(&waiting)
		if err != nil {
			t.Fatalf("read the commits waiting in the test's trigger: %v", err)
		}
		return waiting, waiting != 0
	})
}

func (f *commitFailure) failTheWaitingCommit(t *testing.T) uint32 {
	t.Helper()
	pid := f.awaitWaitingCommit(t)
	if _, err := f.database.Pool.Exec(context.Background(),
		`insert into failing_commit_backends (artifact_id, pid) values ($1, $2)`, f.artifactID, pid); err != nil {
		t.Fatalf("name the backend whose commit fails: %v", err)
	}
	f.freeLock(t)
	return pid
}

func (f *commitFailure) endTheWaitingCommitsSession(t *testing.T) {
	t.Helper()
	var ended bool
	if err := f.database.Pool.QueryRow(context.Background(),
		`select pg_terminate_backend($1)`, f.awaitWaitingCommit(t)).Scan(&ended); err != nil || !ended {
		t.Fatalf("end the session whose commit waits: %t, %v", ended, err)
	}
}

func (f *commitFailure) disarm(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`delete from failing_commit_backends where artifact_id = $1`,
		`delete from failing_commit_documents where artifact_id = $1`,
	} {
		if _, err := f.database.Pool.Exec(ctx, statement, f.artifactID); err != nil {
			t.Fatalf("disarm the commit failure: %v", err)
		}
	}
}

func (f *commitFailure) freeLock(t *testing.T) {
	f.freed.Do(func() {
		if _, err := f.holder.Exec(context.Background(),
			`select pg_advisory_unlock_shared(hashtext('commit-failure:' || $1::text))`, f.artifactID); err != nil {
			t.Errorf("free the commit failure's lock: %v", err)
		}
	})
}

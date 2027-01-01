package upkeep_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The activation's counts fill takes its input tables' lock before its repeatable-read snapshot:
// a writer that holds one of them access exclusive, deletes a window's row and inserts two, and
// commits after the fill queued behind it leaves the fill counting the two rows it committed, not
// the one before it, which a snapshot taken before the lock would count.
func TestTheCountsFillLocksItsInputsBeforeItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"embeddings", "embedding_queue"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			f := openFixture(t, false)
			id := holdUpkeep(t, f)
			must(t, upkeep.NewTestWorker(storetest.RawLeases(t, f.Pool), id).Activate(t.Context()))
			exec(t, f.Pool, `insert into `+table+` (kind, id, text_snapshot, content_hash)
				values ('comment_block', 'FILL-0#b1', 'Before the writer.', 'h0')`)
			leases, pid := oneConnection(t, f.Pool.Config())
			w := upkeep.NewTestWorker(leases, id)

			holder := begin(t, f, pgx.ReadCommitted)
			exec(t, holder, `lock table `+table+` in access exclusive mode`)
			exec(t, holder, `delete from `+table+` where kind = 'comment_block'`)
			exec(t, holder, `insert into `+table+` (kind, id, text_snapshot, content_hash) values
				('comment_block', 'FILL-1#b1', 'Committed by the writer.', 'h1'),
				('comment_block', 'FILL-2#b1', 'Committed by the writer too.', 'h2')`)
			filled := make(chan error, 1)
			go func() { filled <- w.FillCounts(context.WithoutCancel(t.Context())) }()
			if err, early := storetest.WaitForQueuedBehind(t, holder, pid, filled); early {
				t.Fatalf("the counts fill answered %v before it queued behind the writer", err)
			}
			must(t, holder.Commit(t.Context()))
			must(t, testwait.Receive(t, "the counts fill to answer once the writer committed", filled))

			if got := number(t, f, `select coalesce(sum(items), 0)::int from search_upkeep_counts where kind = 'comment_block'`); got != 2 {
				t.Fatalf("the counts fill counted %d comment windows, want the 2 the writer committed before the fill took its lock", got)
			}
		})
	}
}

// The activation's counts fill waits for its input tables past the role's default
// statement_timeout, under its own bounds (upkeep.WholeInputTimeout, and 80 s for the wait): behind a
// writer that holds a table LockWaitPastTheDefault after the fill queued, on a connection that starts
// at a role default of LockWaitRoleDefault and has prepared the read of it (testdb.Warm), the fill
// answers nil.
//
//nolint:paralleltest // it runs the fill under the 200 ms role default storetest.SetRoleDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheCountsFillWaitsForItsInputsPastTheRolesDefault(t *testing.T) {
	f := openFixture(t, false)
	id := holdUpkeep(t, f)
	must(t, upkeep.NewTestWorker(storetest.RawLeases(t, f.Pool), id).Activate(t.Context()))

	storetest.SetRoleDefault(t, f.Store, storetest.LockWaitRoleDefault)
	leases, pid := oneConnection(t, f.Pool.Config())
	connection, err := leases.Acquire(t.Context())
	must(t, err)
	testdb.Warm(t, connection, func(_ context.Context, tx pgx.Tx) error {
		storetest.StatementTimeoutIn(t, tx, "in the warm-up of the fill's connection")
		return nil
	})
	connection.Release()
	if before := storetest.StatementTimeoutIn(t, leases, "on the fill's connection before the fill"); before != storetest.LockWaitRoleDefault {
		t.Fatalf("the fill's connection starts at statement_timeout %s, want the role's default %s, or this test reads nothing", before, storetest.LockWaitRoleDefault)
	}
	w := upkeep.NewTestWorker(leases, id)

	holder := begin(t, f, pgx.ReadCommitted)
	exec(t, holder, `set local statement_timeout = 0`)
	exec(t, holder, `lock table handoffs in access exclusive mode`)
	filled := make(chan error, 1)
	go func() { filled <- w.FillCounts(context.WithoutCancel(t.Context())) }()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, filled); early {
		t.Fatalf("the counts fill answered %v before it queued behind the writer", err)
	}
	storetest.HoldPastTheDefault(t)
	must(t, holder.Commit(t.Context()))
	if err := testwait.Receive(t, "the counts fill to answer once the writer let go", filled); err != nil {
		t.Fatalf("the counts fill answered %v after waiting %s past the role's default of %s, want nil: it waits under its own bound",
			err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
}

// A removal of the older upkeep locks search_upkeep_switched and then the fill's input tables. A fill
// that queues behind it holds none of those tables, so the removal goes on and the fill ends after it.
func TestTheCountsFillHoldsNoInputWhileItWaitsForARemoval(t *testing.T) {
	t.Parallel()
	f := openFixture(t, true)
	id := holdUpkeep(t, f)
	must(t, upkeep.NewTestWorker(storetest.RawLeases(t, f.Pool), id).Activate(t.Context()))
	leases, pid := oneConnection(t, f.Pool.Config())
	w := upkeep.NewTestWorker(leases, id)

	removal := begin(t, f, pgx.ReadCommitted)
	exec(t, removal, `lock table search_upkeep_switched in exclusive mode`)
	filled := make(chan error, 1)
	go func() { filled <- w.FillCounts(context.WithoutCancel(t.Context())) }()
	if err, early := storetest.WaitForQueuedBehind(t, removal, pid, filled); early {
		t.Fatalf("the counts fill answered %v before it queued behind the removal", err)
	}
	exec(t, removal, `lock table embeddings, embedding_queue in access exclusive mode nowait`)
	must(t, removal.Commit(t.Context()))
	must(t, testwait.Receive(t, "the counts fill to answer once the removal committed", filled))
}

// The activation's counts fill has thirty minutes for each statement, eighty seconds for the wait
// for its tables, and a server that ends it once its client is gone. A fill that is cut starts the
// activation over, and nothing embeds until an activation has ended.
func TestTheCountsFillRunsUnderItsOwnBounds(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	w := upkeep.NewTestWorker(storetest.RawLeases(t, f.Pool), holdUpkeep(t, f))
	var statement, wait, client string
	w.BeforeActivationFill(func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select current_setting('statement_timeout'), current_setting('lock_timeout'),
			current_setting('client_connection_check_interval')`).Scan(&statement, &wait, &client)
	})
	must(t, w.Activate(t.Context()))
	if statement != "30min" || wait != "80s" || client != "1s" {
		t.Fatalf("the counts fill runs with statement_timeout %q, lock_timeout %q and client_connection_check_interval %q, want 30min, 80s and 1s",
			statement, wait, client)
	}
}

func holdUpkeep(t *testing.T, f *fixture) uuid.UUID {
	t.Helper()
	id := uuid.New()
	hold, err := duty.TryHold(t.Context(), storetest.RawLeases(t, f.Pool), upkeep.HoldName, id, duty.HoldOptions{
		TTL: time.Minute, Renew: 5 * time.Second, Margin: 2 * time.Second,
	})
	must(t, err)
	if hold == nil {
		t.Fatal("search upkeep hold was not available")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	return id
}

func oneConnection(t *testing.T, config *pgxpool.Config) (*pgxpool.Pool, uint32) {
	t.Helper()
	config = config.Copy()
	config.MinConns, config.MaxConns = 0, 1
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(pool.Close)
	connection, err := pool.Acquire(t.Context())
	must(t, err)
	pid := connection.Conn().PgConn().PID()
	connection.Release()
	return pool, pid
}

package texttrees

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// lockedPartitions is the partitions of text_trees tx's backend holds a lock on, by name, sorted.
func lockedPartitions(t *testing.T, ctx context.Context, tx pgx.Tx) []string {
	t.Helper()
	rows, err := tx.Query(ctx, `select c.relname::text from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and l.locktype = 'relation' and c.relkind = 'r' and c.relname like 'text\_trees\_%'
		order by 1`)
	if err != nil {
		t.Fatalf("read the locks of the read's transaction: %v", err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the locks of the read's transaction: %v", err)
	}
	return slices.Compact(locked)
}

// readInTransaction runs ReadKeys' statement for one key at version on conn, a connection whose
// statements are prepared once and cached (pgx's default) and planned generically
// (plan_cache_mode = force_generic_plan), inside a transaction, and answers the partitions the
// transaction holds a lock on once the statement has run.
func readInTransaction(t *testing.T, ctx context.Context, conn *pgx.Conn, version int) []string {
	t.Helper()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sum := pmdoc.TextSum("A text nobody stored.")
	rows, err := tx.Query(ctx, ReadStatement, version, [][]byte{sum[:]}, []int16{int16(pmdoc.DisplayLatest)})
	if err != nil {
		t.Fatalf("run the read: %v", err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("run the read: %v", err)
	}
	return lockedPartitions(t, ctx, tx)
}

// Once a detach's first step commits, a cached generic read binding the version as $1 locks only the
// attached partitions, not the detaching one, so no read of this release waits on a partition
// retention is dropping. Before the detach the same cached statement locks every partition: a generic
// plan locks them all before it prunes.
func TestAGenericReadLocksOnlyAttachedPartitionsOnceADetachsFirstStepCommits(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	for _, v := range []int{version - 1, version, version + 1} {
		if err := store.EnsureTextTreePartition(ctx, database.Pool, v); err != nil {
			t.Fatalf("make the partition of version %d: %v", v, err)
		}
	}
	detaching := fmt.Sprintf("text_trees_v%d", version-1)

	config := database.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
	reader, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(context.Background()) }()

	// The control: before the detach, the generic plan locks every partition, the detaching one
	// among them.
	if before := readInTransaction(t, ctx, reader, version); !slices.Contains(before, detaching) || !slices.Contains(before, fmt.Sprintf("text_trees_v%d", version)) {
		t.Fatalf("control: before the detach the cached generic read locked %v, want every partition, %s among them", before, detaching)
	}

	// A transaction that holds a lock on text_trees, begun before the detach, which the detach's
	// second step waits for after its first step commits.
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close(context.Background()) }()
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(ctx, `select from public.text_trees limit 0`); err != nil {
		t.Fatal(err)
	}
	detacher, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = detacher.Close(context.Background()) }()
	// The detach runs on a goroutine of its own. Every way out of the test - a failure before the
	// detach ends among them - cancels it and waits for that goroutine before the deferred Close
	// above, since two goroutines on one pgx connection race.
	detachCtx, cancelDetach := context.WithCancel(ctx)
	detached, detachDone := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(detachDone)
		_, err := detacher.Exec(detachCtx, `alter table public.text_trees detach partition public.`+detaching+` concurrently`)
		detached <- err
	}()
	defer func() {
		cancelDetach()
		<-detachDone
	}()
	testwait.Until(t, "the detach's first step to commit", func() (bool, bool) {
		var pending bool
		if err := database.Pool.QueryRow(ctx, `select coalesce((select inhdetachpending from pg_inherits
			where inhrelid = to_regclass('public.' || $1)), false)`, detaching).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending, pending
	})

	after := readInTransaction(t, ctx, reader, version)
	if slices.Contains(after, detaching) {
		t.Errorf("once the detach's first step committed the cached generic read locked %v, %s among them", after, detaching)
	}
	if !slices.Contains(after, fmt.Sprintf("text_trees_v%d", version)) || !slices.Contains(after, fmt.Sprintf("text_trees_v%d", version+1)) {
		t.Errorf("once the detach's first step committed the cached generic read locked %v, want the attached partitions", after)
	}

	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-detached:
		if err != nil {
			t.Fatalf("the detach: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the detach did not end within 30 s of the holder's rollback")
	}
}

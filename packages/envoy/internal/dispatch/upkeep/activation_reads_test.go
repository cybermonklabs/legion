package upkeep_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

// No batch of the activation reads the whole of a table that grows with the windows: neither the
// ages nor the queue, which both start empty. Each batch takes the plan that its connection keeps,
// so a plan made for an empty table would read all of it in every batch, however large it grows.
// The counts fill reads the queue once.
func TestNoBatchOfTheActivationReadsAWholeTable(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	const batches = 8
	seed := begin(t, f, pgx.ReadCommitted)
	exec(t, seed, `set local session_replication_role = replica`)
	exec(t, seed, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
		select 'comment_block', 'READ-' || n || '#b1', 'Text ' || n, 'h', case when n % 2 = 0 then 'h' end, 'm',
			case when n % 2 = 0 then ('[1' || repeat(',0', 1535) || ']')::vector end
		from generate_series(1, $1::int) n`, 2*batches*upkeep.BatchSize)
	must(t, seed.Commit(t.Context()))

	leases, _ := oneConnection(t, f.Pool.Config())
	must(t, upkeep.NewTestWorker(leases, holdUpkeep(t, f)).Activate(t.Context()))
	exec(t, leases, `select pg_stat_force_next_flush()`)
	if ages, queued := number(t, f, `select count(*)::int from search_upkeep_window_ages`),
		number(t, f, `select count(*)::int from embedding_queue`); ages != batches*upkeep.BatchSize || queued != batches*upkeep.BatchSize {
		t.Fatalf("the activation left %d ages and %d queued windows, want %d of each, or its batches were too few to keep a plan",
			ages, queued, batches*upkeep.BatchSize)
	}
	if scans := number(t, f, `select seq_scan::int from pg_stat_user_tables where relname = 'search_upkeep_window_ages'`); scans > 1 {
		t.Errorf("search_upkeep_window_ages was read whole %d times, want this test's own count alone", scans)
	}
	if scans := number(t, f, `select seq_scan::int from pg_stat_user_tables where relname = 'embedding_queue'`); scans > 2 {
		t.Errorf("embedding_queue was read whole %d times, want the counts fill's read and this test's own count alone", scans)
	}
}

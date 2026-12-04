package docs

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A live write's appended rows carry the time of its commit, not of its transaction's start
// (dispatch://INFRA-7453, plan section 13): `doc_updates.created_at` is written as
// `clock_timestamp()` by a statement among the last of the write phase's one batch, so
// compaction's tail rule, which folds only rows older than compactTail by that column
// (docs/compaction.go:40-51), reads a live write's rows as young for the two minutes after the
// write rather than after its transaction opened.
//
// This is a test of new behaviour: at the base every insert into doc_updates takes the column's
// default, the transaction's start (docs/append_writes.go:171-174,
// store/migrations/0001_init.up.sql:31-33), so its first row - the bare path - fails there
// through the EDITCOST-EXPECTED marker, on the row's created_at standing before a
// clock_timestamp() sampled inside the same batch.
//
// The hook it reaches by reflection, which only the head holds (callServiceHookForTest; the
// contract the head implements):
//
//   - SetCommitClockSampleForTest(sample func(time.Time)): makes every live write of this
//     service queue `select clock_timestamp()` in its write phase's one batch, after
//     commitWrites has added its own statements (the settlement credit and the append
//     announcement) and immediately before the statement that stamps the write's rows, and call
//     sample with the time that statement read. A nil function takes the hook off. The sample is
//     therefore the latest moment before the stamp: a build that stamped the rows at their
//     insert, before a slower later statement of the same batch, leaves them older than the
//     sample and fails this test.
func TestALiveWritesRowsAreStampedAtTheCommit(t *testing.T) {
	t.Parallel()
	// The bare path first: it is the row this test fails the base on.
	stampedRowsAreAtTheCommit(t, "bare path", false)
	stampedRowsAreAtTheCommit(t, "tracked path", true)
}

// stampedRowsAreAtTheCommit joins a live write of a document of its own, commits it, and requires
// every row it appended to be stamped at or after a clock read taken inside the same batch after
// the batch's other statements. tracked opens the write's transaction with a BeforeCommit step,
// as a keyed request's transaction is opened (store.WithBeforeCommit, store/pool.go:1186-1201),
// so the stamp is read on a transaction whose COMMIT does more work than a bare one's.
func stampedRowsAreAtTheCommit(t *testing.T, row string, tracked bool) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	highest := highestStoredVersion(t, service, artifactID)

	var sampled time.Time
	sample := func(at time.Time) { sampled = at }
	_, atHead := callServiceHookForTest(t, service, "SetCommitClockSampleForTest", sample)
	if atHead {
		defer callServiceHookForTest(t, service, "SetCommitClockSampleForTest", (func(time.Time))(nil))
	}

	ctx := context.Background()
	if tracked {
		ctx = store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select pg_sleep(0.01)`)
			return err
		})
	}
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin the write's transaction: %v", row, err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
		{Op: "replace", Find: "First.", With: "First, agent."},
	}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
		t.Fatalf("%s: the agent's edit: %v", row, err)
	}
	if !atHead {
		// The base has no such statement of its own, so the test queues one on the same batch
		// (Ledger.Queue, docs/ledger.go:234-243): a seam the base has, and the latest moment the
		// test can read the clock from inside the write phase there.
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			b.Queue("sample the commit clock", `select clock_timestamp()`).QueryRow(func(scan pgx.Row) error {
				return scan.Scan(&sampled)
			})
			return nil
		}); err != nil {
			t.Fatalf("%s: queue the clock sample on the write phase: %v", row, err)
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("%s: commit the agent's edit: %v", row, err)
	}
	if sampled.IsZero() {
		t.Fatalf("%s: no clock_timestamp() was read inside the write phase's batch, so this row measures nothing", row)
	}

	stamps := storedRowStamps(t, service, artifactID, highest)
	if len(stamps) == 0 {
		t.Fatalf("%s: the write appended no row above version %d", row, highest)
	}
	for _, stamp := range stamps {
		if stamp.createdAt.Before(sampled) {
			failAsExpectedAtBase(t, "a live write's rows are stamped at the commit", row,
				"the row of version %d is stamped %s, before the %s the batch read after its other statements: the row took the transaction's start",
				stamp.version, stamp.createdAt.UTC().Format(time.RFC3339Nano), sampled.UTC().Format(time.RFC3339Nano))
		}
	}
}

// storedRowStamp is one stored update's version and the time it is stamped with.
type storedRowStamp struct {
	version   int64
	createdAt time.Time
}

// storedRowStamps is the version and created_at of every stored update of the document above
// version, oldest first.
func storedRowStamps(t *testing.T, service *Service, artifactID string, above int64) []storedRowStamp {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		select version, created_at from doc_updates where artifact_id = $1 and version > $2 order by version
	`, artifactID, above)
	if err != nil {
		t.Fatalf("read the stored updates' stamps: %v", err)
	}
	defer rows.Close()
	var stamps []storedRowStamp
	for rows.Next() {
		var stamp storedRowStamp
		if err := rows.Scan(&stamp.version, &stamp.createdAt); err != nil {
			t.Fatalf("read a stored update's stamp: %v", err)
		}
		stamps = append(stamps, stamp)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored updates' stamps: %v", err)
	}
	return stamps
}

// highestStoredVersion is the newest stored update's version, 0 for a document with none.
func highestStoredVersion(t *testing.T, service *Service, artifactID string) int64 {
	t.Helper()
	var highest int64
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(max(version), 0) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&highest); err != nil {
		t.Fatalf("read the document's newest stored update: %v", err)
	}
	return highest
}

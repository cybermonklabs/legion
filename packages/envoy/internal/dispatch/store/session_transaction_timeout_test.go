package store

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sessionTransactionTimeout is the session default of transaction_timeout that a store
// withSessionTransactionTimeout opens hands every transaction at its begin, as a role, a database
// or a connection's options can: past each bound a transaction of the store sets for itself, and
// within the 5 s every transaction of Dispatch keeps.
const sessionTransactionTimeout = 5 * time.Second

// withSessionTransactionTimeout is a store on db's database, with db's attach bounds, whose every
// connection starts with transaction_timeout at sessionTransactionTimeout.
func withSessionTransactionTimeout(t *testing.T, db *Store) *Store {
	t.Helper()
	config := db.Pool.Config()
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = map[string]string{}
	}
	config.ConnConfig.RuntimeParams["transaction_timeout"] = strconv.FormatInt(sessionTransactionTimeout.Milliseconds(), 10)
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool whose sessions default transaction_timeout to %s: %v", sessionTransactionTimeout, err)
	}
	t.Cleanup(pool.Close)
	timed := &Store{Pool: NewPool(pool), meaningAttachBounds: db.meaningAttachBounds}
	var setting string
	if err := timed.Pool.QueryRow(context.Background(), `show transaction_timeout`).Scan(&setting); err != nil {
		t.Fatalf("read the session default of transaction_timeout: %v", err)
	}
	if setting != "5s" {
		t.Fatalf("the store's sessions default transaction_timeout to %q, want 5s", setting)
	}
	return timed
}

// A repair batch's transaction ends at its own 4.5 s transaction_timeout under a session default of
// 5 s (withSessionTransactionTimeout), since its bounds set transaction_timeout to 0 before 4.5 s.
// LABL-1's queued repair, with no copy yet, writes the copy in its insert phase's batch, whose
// insert into LABL's partition a trigger makes take 3 s and whose record of the next batch in the
// queue entry another makes take 1.6 s: each is inside the batch's 3.5 s statement bound, and the
// two pass its 4.5 s transaction bound. The batch ends at 4.5 s with SQLSTATE 25P04, logs
// meaningVectorOwnerRepairPassedBound in its insert phase, writes no copy and leaves the entry
// queued at that phase. Its control is the bounds without the 0 (control cZ), whose batch the
// session default's timer, still running from the begin, leaves to commit after 4.6 s.
func TestAnOwnerRepairBatchEndsAtItsOwnTransactionBoundUnderASessionDefault(t *testing.T) {
	// Not parallel: it reads the repair's lines through the default logger (logtest.SetDefault).
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "queue LABL-1's repair with no copy, and slow its insert phase's batch", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'test', 'v1', 'v1', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now());
		truncate meaning_vectors;
		delete from meaning_vectors_owner_repairs;
		insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at) values ('issue', 'LABL-1', clock_timestamp());
		create function slow_copy() returns trigger language plpgsql as $$ begin perform pg_sleep(3); return new; end $$;
		create trigger slow_copy before insert on meaning_vectors_p_labl for each row execute function slow_copy();
		create function slow_entry() returns trigger language plpgsql as $$ begin perform pg_sleep(1.6); return coalesce(new, old); end $$;
		create trigger slow_entry before update or delete on meaning_vectors_owner_repairs for each row execute function slow_entry()`)
	timed := withSessionTransactionTimeout(t, db)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	stop := oldestTransaction(t, db)
	n, err := RepairMeaningVectorOwners(ctx, timed.Pool, 10, DefaultMeaningVectorOwnerRepairCopies)
	oldest := stop()
	if err != nil || n != 0 {
		t.Fatalf("the repair repaired %d, %v; want none, its insert phase's batch ended at its bound; its oldest transaction was open %s", n, err, oldest)
	}
	passed := loggedLines(records, meaningVectorOwnerRepairPassedBound)
	if len(passed) != 1 {
		t.Fatalf("the repair logged %d batches past a bound, want one; its oldest transaction was open %s", len(passed), oldest)
	}
	phase, code := loggedAttr(t, passed[0], "phase").String(), loggedAttr(t, passed[0], "code").String()
	ended := loggedAttr(t, passed[0], "error").String()
	if phase != "insert" || code != "25P04" {
		t.Errorf("the batch past its bound logged phase %s and code %q (%s); want insert and the transaction timeout's 25P04", phase, code, ended)
	}
	if oldest >= 4500*time.Millisecond+200*time.Millisecond {
		t.Errorf("the batch's transaction stayed open %s, want it ended at its own 4.5 s bound, not the session default's %s", oldest, sessionTransactionTimeout)
	}
	copies := repairCount(t, db, `select count(*) from meaning_vectors where kind = 'issue' and id = 'LABL-1'`)
	queued := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where kind = 'issue' and owner_id = 'LABL-1' and repair_phase = 'insert'`)
	if copies != 0 || queued != 1 {
		t.Fatalf("after the batch ended at its bound LABL-1 has %d copies and %d entries queued at the insert phase, want none and one", copies, queued)
	}
	t.Logf("the batch ended at its bound with %s; the oldest transaction was open %s", ended, oldest)
}

// A project-key fill batch's transaction ends at its own 4.5 s transaction_timeout under a session
// default of 5 s (withSessionTransactionTimeout), since its bounds set transaction_timeout to 0
// before 4.5 s. With the batch's statement bound lifted to 10 s, a trigger makes the first label
// take 6 s, so the first batch's statement outlasts the transaction bound. The batch ends with
// SQLSTATE 25P04, its transaction open under 4.75 s, and the pass logs the halving of the next
// batch with that code; the later labels are quick, and the pass labels every row. Its control is
// the bounds without the 0 (control cZ), whose first batch the session default's timer, still
// running from the begin, ends at 5 s instead.
func TestAProjectKeyFillBatchEndsAtItsOwnTransactionBoundUnderASessionDefault(t *testing.T) {
	// Not parallel: it lifts embeddingProjectKeyFillStatementBound and reads the fill's lines
	// through the default logger (logtest.SetDefault).
	was := embeddingProjectKeyFillStatementBound
	t.Cleanup(func() { embeddingProjectKeyFillStatementBound = was })
	embeddingProjectKeyFillStatementBound = 10 * time.Second
	database, stored := openFillTestStore(t, 3)
	ctx := testwait.Context(t)
	execFixture(t, ctx, database, "make the first label take 6 s", `
		create sequence slow_label_tries;
		create function slow_label() returns trigger language plpgsql as $$
		  begin perform pg_sleep(case when nextval('slow_label_tries') = 1 then 6 else 0 end); return new; end $$;
		create trigger slow_label after update of project_key on embeddings for each row
		  when (new.project_key is not null) execute function slow_label()`)
	timed := withSessionTransactionTimeout(t, database)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	stop := oldestTransaction(t, database)
	labelled, err := timed.fillEmbeddingProjectKeys(ctx, 4)
	oldest := stop()
	if err != nil || labelled != stored {
		t.Fatalf("the fill labelled %d rows, %v; want all %d; its oldest transaction was open %s", labelled, err, stored, oldest)
	}
	halved := loggedLines(records, embeddingProjectKeyHalvedLine)
	if len(halved) != 1 {
		t.Fatalf("the fill halved its batch %d times, want once; its oldest transaction was open %s", len(halved), oldest)
	}
	if code := loggedAttr(t, halved[0], "code").String(); code != "25P04" {
		t.Errorf("the halving line names code %q (%s), want the transaction timeout's 25P04", code, loggedAttr(t, halved[0], "error"))
	}
	if oldest >= embeddingProjectKeyFillTransactionBound+250*time.Millisecond {
		t.Errorf("a batch's transaction stayed open %s, want the first ended at its own %s bound, not the session default's %s", oldest, embeddingProjectKeyFillTransactionBound, sessionTransactionTimeout)
	}
	t.Logf("the first batch ended with %s; the oldest transaction was open %s", loggedAttr(t, halved[0], "error"), oldest)
}

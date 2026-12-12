package store

import (
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// commitEmbeddingsStatement is embedqueue's commitEmbeddings statement (embedqueue/queue.go),
// which this package's tests cannot import: the write of a window's new vector, whose trigger
// writes its code. $1 to $4 are the kinds, ids, content hashes and vector literals, $5 the model.
const commitEmbeddingsStatement = `
	update embeddings e
	set embedding = v.embedding::vector, embedded_hash = e.content_hash, model = $5,
	    embedded_at = now(), attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
	from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as v(kind, id, content_hash, embedding)
	where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
	returning e.kind`

// meaningVectorLiteral is a vector of 1,536 dimensions drawn from n, as pgvector reads one: the
// same vector meaningVectorSQL draws for n.
func meaningVectorLiteral(n int) string {
	var literal strings.Builder
	literal.WriteByte('[')
	for i := 1; i <= 1536; i++ {
		if i > 1 {
			literal.WriteByte(',')
		}
		literal.WriteString(strconv.FormatFloat(float64(float32(math.Sin(float64(n)*0.731+float64(i)*1.3))), 'g', -1, 32))
	}
	literal.WriteByte(']')
	return literal.String()
}

// commitVector writes vector n into window (of kind) as commitEmbeddings does, on q, and fails the
// test unless it wrote the row.
func commitVector(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, kind, window string, n int) error {
	rows, err := q.Query(ctx, commitEmbeddingsStatement,
		[]string{kind}, []string{window}, []string{fmt.Sprintf("%x", md5Sum(window))}, []string{meaningVectorLiteral(n)}, "embed-v2")
	if err != nil {
		return err
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(written) != 1 {
		return fmt.Errorf("the commit of %s wrote %d rows, want one", window, len(written))
	}
	return nil
}

// codeIsVector answers whether window's code holds vector n's key.
func codeIsVector(t *testing.T, database *Store, kind, window string, n int) bool {
	t.Helper()
	var is bool
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select c.bits = public.binary_quantize($3::vector)::bit(1536) from `+currentMeaningCodeSet.CodeTable(kind)+` c where c.id = $2), false)
		   and exists (select 1 from meaning_halfvecs h where h.kind = $1 and h.id = $2 and h.embedding = $3::vector::halfvec(1536))`,
		kind, window, meaningVectorLiteral(n)).Scan(&is); err != nil {
		t.Fatalf("read %s's code: %v", window, err)
	}
	return is
}

// heldBatch holds a batch inside its transaction (meaningCodesFillBetween) until released, and
// says where it stands: the backend it runs on once it is held.
type heldBatch struct {
	held    chan uint32
	release chan struct{}
}

func newHeldBatch() *heldBatch {
	return &heldBatch{held: make(chan uint32, 1), release: make(chan struct{})}
}

func (h *heldBatch) hold(ctx context.Context, tx pgx.Tx) {
	var pid uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		panic(err)
	}
	h.held <- pid
	<-h.release
}

// writerTx is a transaction of a writer the test drives, on a connection of its own.
type writerTx struct {
	tx  pgx.Tx
	pid uint32
}

func beginWriter(t *testing.T, database *Store) writerTx {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var pid uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return writerTx{tx: tx, pid: pid}
}

// blockedBy answers whether the backend waiter queues on a lock the backend holder holds,
// read from pg_locks through pg_blocking_pids.
func blockedBy(t *testing.T, database *Store, waiter, holder uint32) bool {
	t.Helper()
	var blocked bool
	if err := database.Pool.QueryRow(context.Background(), `select $2::int = any(pg_blocking_pids($1::int))`, waiter, holder).Scan(&blocked); err != nil {
		t.Fatalf("read whether %d waits on %d: %v", waiter, holder, err)
	}
	return blocked
}

// anyBlockedBy answers whether some backend of this database queues on a lock holder holds.
func anyBlockedBy(t *testing.T, database *Store, holder uint32) bool {
	t.Helper()
	var blocked bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from pg_stat_activity a
		                where a.datname = current_database() and $1::int = any(pg_blocking_pids(a.pid)))`, holder).Scan(&blocked); err != nil {
		t.Fatalf("read whether a backend waits on %d: %v", holder, err)
	}
	return blocked
}

// staleMeaningCodesBatch is a fill batch of the form the fill must not take, a test's control: it
// reads its rows' keys and vectors with no lock, waits at hold, and then writes what it read with
// `on conflict do update`, over whatever a writer wrote in between.
func staleMeaningCodesBatch(hold func(context.Context, pgx.Tx)) func(context.Context, pgx.Tx, string, MeaningCodeSet, string, string) (meaningCodesBatch, error) {
	return func(ctx context.Context, tx pgx.Tx, _ string, set MeaningCodeSet, kind, after string) (meaningCodesBatch, error) {
		var payload []byte
		var keys []string
		if err := tx.QueryRow(ctx, `
			with read as (
				select e.kind, e.id, e.model, e.embedded_at, e.covers,
				       public.binary_quantize(e.embedding)::bit(1536)::text as bits, e.embedding::halfvec(1536)::text as half
				  from embeddings e
				 where e.kind = $1 and e.id > $2 and e.embedding is not null and e.model is not null and e.embedded_at is not null
				 order by e.id limit $3)
			select coalesce(jsonb_agg(read), '[]'), array(select id from read order by id) from read`,
			kind, after, MeaningCodesFillBatch).Scan(&payload, &keys); err != nil {
			return meaningCodesBatch{}, err
		}
		hold(ctx, tx)
		var coded, halved int64
		if err := tx.QueryRow(ctx, `
			with read as (
				select * from jsonb_to_recordset($1::jsonb) as r (kind text, id text, model text, embedded_at timestamptz,
				                                                  covers text[], bits text, half text)
			), coded as (
				insert into `+set.CodeTable(kind)+` (id, owner_id, issue_key, project_key, author_id, author_kind, model, embedded_at, bits)
				select r.id, o.owner_id, o.issue_key, o.project_key, o.author_id, o.author_kind, r.model, r.embedded_at, r.bits::bit(1536)
				  from read r cross join lateral meaning_code_owner(r.kind, r.id) o
				on conflict (id) do update set model = excluded.model, embedded_at = excluded.embedded_at, bits = excluded.bits
				returning 1
			), halved as (
				insert into meaning_halfvecs (kind, id, embedding, covers)
				select r.kind, r.id, r.half::halfvec(1536), r.covers from read r
				on conflict (kind, id) do update set embedding = excluded.embedding, covers = excluded.covers
				returning 1
			)
			select (select count(*) from coded), (select count(*) from halved)`, payload).Scan(&coded, &halved); err != nil {
			return meaningCodesBatch{}, err
		}
		written := meaningCodesBatch{keys: keys, coded: coded, halved: halved}
		if len(keys) > 0 {
			written.spanEnd = keys[len(keys)-1]
		}
		return written, nil
	}
}

// unlockedMeaningCodesBatch is the fill's own batch statement without `for share of e skip
// locked`, as the batch read its rows before it took them: a test's control.
func unlockedMeaningCodesBatch(ctx context.Context, tx pgx.Tx, phase string, set MeaningCodeSet, kind, after string) (meaningCodesBatch, error) {
	statement, args := meaningCodesBatchSQL(phase, set, kind, after)
	unlocked := strings.Replace(statement, "for share of e skip locked", "", 1)
	if unlocked == statement {
		return meaningCodesBatch{}, errors.New("the batch statement holds no `for share of e skip locked` to take out")
	}
	var written meaningCodesBatch
	if err := tx.QueryRow(ctx, unlocked, args...).Scan(&written.keys, &written.spanEnd, &written.coded, &written.halved); err != nil {
		return meaningCodesBatch{}, err
	}
	return written, nil
}

// T3. The fill codes every window stored before the triggers, 2,500 of them in five batches of
// MeaningCodesFillBatch and the sweep and reconcile after, reaches done, and leaves the tables
// equal to their source; a second pass over the same windows writes nothing.
//
// Negative control: a fill stopped after two batches leaves the comparison reporting the 1,500
// windows it had not reached.
func TestTheMeaningCodesFillCodesEveryStoredVectorOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	seedMeaningWindows(t, database, "ONCE", 1250, 1250)
	uncodeMeaningWindows(t, database)
	for range 2 {
		if _, err := database.FillMeaningCodes(ctx, currentMeaningCodeSet); err != nil {
			t.Fatal(err)
		}
	}
	differences, err := database.MeaningCodesDifferences(ctx, currentMeaningCodeSet)
	if err != nil {
		t.Fatal(err)
	}
	missing := 0
	for _, difference := range differences {
		if strings.HasSuffix(difference, ": missing") {
			missing++
		}
	}
	if missing != 1500 || len(differences) != 1500 {
		t.Fatalf("after two batches the comparison reports %d differences, %d of them missing; the control needs the 1,500 windows not reached", len(differences), missing)
	}
	t.Logf("control: after two batches the comparison reports %d windows, the first %q", len(differences), differences[0])

	var coded, halved int64
	batches := fillMeaningCodesToDone(t, database, currentMeaningCodeSet)
	for _, batch := range batches {
		coded, halved = coded+batch.Coded, halved+batch.Halved
	}
	if coded != 1500 || halved != 1500 {
		t.Errorf("the rest of the fill wrote %d codes and %d half-precision rows; want the 1,500 windows left", coded, halved)
	}
	requireMeaningCodesTrue(t, database, currentMeaningCodeSet, "after the fill")

	execMeaning(t, database.Pool, `update meaning_codes_sets set phase = 'fill', kind = 'comment_block', id = '', sweeps = 0 where suffix = ''`)
	coded, halved = 0, 0
	for _, batch := range fillMeaningCodesToDone(t, database, currentMeaningCodeSet) {
		coded, halved = coded+batch.Coded, halved+batch.Halved
	}
	if coded != 0 || halved != 0 {
		t.Errorf("a second pass wrote %d codes and %d half-precision rows; want none", coded, halved)
	}
}

// T4. A writer of a row a fill batch holds waits for the batch, and then its new vector is the
// code: the batch took its rows `for share skip locked` and inserted `on conflict do nothing`, so
// it neither waited on the writer nor overwrote what the writer's trigger wrote after it.
//
// Negative control: a batch that reads its rows unlocked, waits at the same place, and writes `on
// conflict do update` lets the writer commit at once, then overwrites the writer's code with the
// key it read before, which the assertion reports.
func TestAWriterOfAFillHeldRowWaitsAndWins(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		ctx := context.Background()
		database := openTestStore(t)
		seeded := seedMeaningWindows(t, database, "WINS", 4, 0)
		uncodeMeaningWindows(t, database)
		window := seeded.commentWindows[2]
		held := newHeldBatch()
		form := meaningCodesFill{meaningCodesFillBetween: func(ctx context.Context, tx pgx.Tx, _ string, _ []string) { held.hold(ctx, tx) }}
		if control {
			form = meaningCodesFill{batch: staleMeaningCodesBatch(held.hold)}
		}
		batchDone := make(chan error, 1)
		go func() { _, err := database.fillMeaningCodes(ctx, currentMeaningCodeSet, form); batchDone <- err }()
		batchPid := testwait.Receive(t, "the batch held inside its transaction", held.held)

		writer := beginWriter(t, database)
		writerDone := make(chan error, 1)
		go func() { writerDone <- commitVector(ctx, writer.tx, "comment_block", window, 777) }()
		if control {
			if err := testwait.Receive(t, "the writer's commit while the unlocked batch is held", writerDone); err != nil {
				t.Fatalf("control: the writer: %v", err)
			}
			if err := writer.tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		} else {
			testwait.Eventually(t, "the writer to queue behind the batch", func() bool { return blockedBy(t, database, writer.pid, batchPid) })
		}
		close(held.release)
		if err := testwait.Receive(t, "the batch's commit", batchDone); err != nil {
			t.Fatalf("control %v: the batch: %v", control, err)
		}
		if !control {
			if err := testwait.Receive(t, "the writer's update once the batch committed", writerDone); err != nil {
				t.Fatalf("the writer: %v", err)
			}
			if err := writer.tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		wins := codeIsVector(t, database, "comment_block", window, 777)
		switch {
		case !control && !wins:
			t.Errorf("after the writer's commit %s's code is not its new vector: the batch overwrote it", window)
		case control && wins:
			t.Error("control: the unlocked do-update batch left the writer's vector, so this test's schedule proves nothing")
		case control:
			differences, err := database.MeaningCodesDifferences(ctx, currentMeaningCodeSet)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("control: the unlocked do-update batch overwrote the writer's code; the comparison reports %v", differences)
		}
	}
}

// T27b. A covers change of a row a fill batch holds waits for the batch, and after its commit the
// half-precision row holds the new covers.
//
// Negative control: T4's control batch (unlocked, `on conflict do update`) lets the covers change
// commit at once and then writes back the covers it read before, which the assertion reports.
func TestACoversChangeOfAFillHeldRowWaitsAndWins(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		ctx := context.Background()
		database := openTestStore(t)
		seeded := seedMeaningWindows(t, database, "CWIN", 4, 0)
		uncodeMeaningWindows(t, database)
		window := seeded.commentWindows[1]
		held := newHeldBatch()
		form := meaningCodesFill{meaningCodesFillBetween: func(ctx context.Context, tx pgx.Tx, _ string, _ []string) { held.hold(ctx, tx) }}
		if control {
			form = meaningCodesFill{batch: staleMeaningCodesBatch(held.hold)}
		}
		batchDone := make(chan error, 1)
		go func() { _, err := database.fillMeaningCodes(ctx, currentMeaningCodeSet, form); batchDone <- err }()
		batchPid := testwait.Receive(t, "the batch held inside its transaction", held.held)

		writer := beginWriter(t, database)
		writerDone := make(chan error, 1)
		go func() {
			_, err := writer.tx.Exec(ctx, `select embeddings_enqueue_window('comment_block', $1, 'A remark, rewritten', array['b1', 'b7'])`, window)
			writerDone <- err
		}()
		if control {
			if err := testwait.Receive(t, "the covers change while the unlocked batch is held", writerDone); err != nil {
				t.Fatal(err)
			}
			if err := writer.tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		} else {
			testwait.Eventually(t, "the covers change to queue behind the batch", func() bool { return blockedBy(t, database, writer.pid, batchPid) })
		}
		close(held.release)
		if err := testwait.Receive(t, "the batch's commit", batchDone); err != nil {
			t.Fatalf("control %v: the batch: %v", control, err)
		}
		if !control {
			if err := testwait.Receive(t, "the covers change once the batch committed", writerDone); err != nil {
				t.Fatal(err)
			}
			if err := writer.tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		var covers []string
		if err := database.Pool.QueryRow(ctx, `select covers from meaning_halfvecs where kind = 'comment_block' and id = $1`, window).Scan(&covers); err != nil {
			t.Fatalf("read %s's covers: %v", window, err)
		}
		wins := slices.Equal(covers, []string{"b1", "b7"})
		switch {
		case !control && !wins:
			t.Errorf("after the covers change %s's covers = %v; want the new ones", window, covers)
		case control && wins:
			t.Error("control: the unlocked do-update batch kept the new covers, so this test's schedule proves nothing")
		case control:
			t.Logf("control: the unlocked do-update batch wrote back %s's old covers %v", window, covers)
		}
	}
}

// T5. A row a writer holds while a fill batch passes is skipped, never read stale; if that writer
// rolls back, the row is still uncoded once the fill has passed it, and the sweep codes it.
//
// Negative control: the count of windows uncoded with an owner is asserted to be the one skipped
// row before the sweep runs, so the sweep's coding of it is seen.
func TestTheSweepCodesARowAWriterHeldAndRolledBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	seeded := seedMeaningWindows(t, database, "BACK", 5, 0)
	uncodeMeaningWindows(t, database)
	skipped := seeded.commentWindows[2]
	writer := beginWriter(t, database)
	if err := commitVector(ctx, writer.tx, "comment_block", skipped, 555); err != nil {
		t.Fatal(err)
	}
	progress, err := database.FillMeaningCodes(ctx, currentMeaningCodeSet)
	if err != nil {
		t.Fatal(err)
	}
	if progress.Coded != 4 {
		t.Fatalf("the batch beside the held row coded %d windows; want the four it could take", progress.Coded)
	}
	if err := writer.tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// Past the comments' last key, and through the documents, which hold none.
	for range 2 {
		if _, err := database.FillMeaningCodes(ctx, currentMeaningCodeSet); err != nil {
			t.Fatal(err)
		}
	}
	var phase string
	if err := database.Pool.QueryRow(ctx, `select phase from meaning_codes_sets where suffix = ''`).Scan(&phase); err != nil || phase != MeaningCodesPhaseSweep {
		t.Fatalf("the set's phase = %q (%v) after the fill's pass; want the sweep", phase, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	uncoded, err := countMeaningCodesUncoded(ctx, tx, currentMeaningCodeSet)
	_ = tx.Rollback(ctx)
	if err != nil || uncoded != 1 {
		t.Fatalf("before the sweep %d windows are uncoded (%v); the control needs the one skipped row", uncoded, err)
	}
	t.Logf("control: before the sweep %d window is uncoded, %s", uncoded, skipped)
	fillMeaningCodesToDone(t, database, currentMeaningCodeSet)
	requireMeaningCodesTrue(t, database, currentMeaningCodeSet, "after the sweep")
}

// T31. The fill and a store of vectors cannot deadlock, on the schedule that deadlocks a batch
// that reads its rows unlocked: (1) a writer updates B through commitEmbeddings' statement and
// holds; (2) a fill batch over {A, B} runs as far as it can; (3) the writer updates A. The batch
// skips B, holds A until it commits, the writer then updates A and commits, and B is coded by its
// own trigger.
//
// Negative control: the same schedule with the batch statement unlocked (no `for share skip
// locked`) ends in a deadlock, SQLSTATE 40P01: the batch waits for the writer's code of B, and the
// writer for the batch's code of A.
func TestTheFillAndAStoreCannotDeadlock(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		ctx := context.Background()
		database := openTestStore(t)
		seeded := seedMeaningWindows(t, database, "DEAD", 2, 0)
		uncodeMeaningWindows(t, database)
		a, b := seeded.commentWindows[0], seeded.commentWindows[1]

		writer := beginWriter(t, database)
		if err := commitVector(ctx, writer.tx, "comment_block", b, 9001); err != nil {
			t.Fatal(err)
		}
		held := newHeldBatch()
		form := meaningCodesFill{meaningCodesFillBetween: func(ctx context.Context, tx pgx.Tx, _ string, _ []string) { held.hold(ctx, tx) }}
		if control {
			form.batch = unlockedMeaningCodesBatch
		}
		batchDone := make(chan error, 1)
		go func() { _, err := database.fillMeaningCodes(ctx, currentMeaningCodeSet, form); batchDone <- err }()
		var batchPid uint32
		testwait.Eventually(t, "the batch to be held or to queue behind the writer", func() bool {
			select {
			case batchPid = <-held.held:
				return true
			default:
				return anyBlockedBy(t, database, writer.pid)
			}
		})
		writerDone := make(chan error, 1)
		go func() { writerDone <- commitVector(ctx, writer.tx, "comment_block", a, 9002) }()
		if !control {
			testwait.Eventually(t, "the writer to queue behind the batch", func() bool { return blockedBy(t, database, writer.pid, batchPid) })
			close(held.release)
		}
		var batchErr, writerErr error
		if control {
			// One side's deadlock check ends it; the other then goes on.
			select {
			case batchErr = <-batchDone:
				writerErr = testwait.Receive(t, "the writer", writerDone)
			case writerErr = <-writerDone:
				close(held.release)
				batchErr = testwait.Receive(t, "the batch", batchDone)
			}
		} else {
			batchErr = testwait.Receive(t, "the batch", batchDone)
			writerErr = testwait.Receive(t, "the writer", writerDone)
		}
		if writerErr == nil {
			writerErr = writer.tx.Commit(ctx)
		}
		deadlocked := isSQLState(batchErr, "40P01") || isSQLState(writerErr, "40P01")
		switch {
		case !control && (batchErr != nil || writerErr != nil):
			t.Errorf("the batch answered %v and the writer %v; want both committed", batchErr, writerErr)
		case !control:
			if !codeIsVector(t, database, "comment_block", b, 9001) || !codeIsVector(t, database, "comment_block", a, 9002) {
				t.Error("after both committed, A's or B's code is not the writer's vector")
			}
		case control && !deadlocked:
			t.Errorf("control: the unlocked batch answered %v and the writer %v; the control needs a deadlock (40P01)", batchErr, writerErr)
		default:
			t.Logf("control: the unlocked batch answered %v and the writer %v", batchErr, writerErr)
		}
	}
}

// T31b. A reconcile batch and a store of vectors cannot deadlock either: reconcile locks the codes
// it would delete `for update skip locked`, so it skips the code a writer holds, and the writer's
// next row waits for reconcile's commit and then writes its code anew.
//
// Negative control: the same schedule with reconcile's `for update` waiting for the writer's code
// ends in a deadlock, SQLSTATE 40P01.
func TestReconcileAndAStoreCannotDeadlock(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		ctx := context.Background()
		database := openTestStore(t)
		seeded := seedMeaningWindows(t, database, "RECN", 2, 0)
		a, b := seeded.commentWindows[0], seeded.commentWindows[1]
		// Both codes stand with no vector at their source, as a vector dropped with the triggers
		// off leaves them: reconcile's to delete.
		execMeaning(t, database.Pool, `alter table embeddings disable trigger meaning_codes_b_update`)
		execMeaning(t, database.Pool, `update embeddings set embedding = null where kind = 'comment_block'`)
		execMeaning(t, database.Pool, `alter table embeddings enable trigger meaning_codes_b_update`)
		execMeaning(t, database.Pool, `update meaning_codes_sets set phase = 'reconcile', kind = 'comment_block', id = '', sweeps = 0 where suffix = ''`)

		writer := beginWriter(t, database)
		if err := commitVector(ctx, writer.tx, "comment_block", b, 4242); err != nil {
			t.Fatal(err)
		}
		held := newHeldBatch()
		form := meaningCodesFill{meaningCodesFillBetween: func(ctx context.Context, tx pgx.Tx, _ string, _ []string) { held.hold(ctx, tx) }}
		if control {
			form.lockForUpdate = "for update"
		}
		batchDone := make(chan error, 1)
		go func() { _, err := database.fillMeaningCodes(ctx, currentMeaningCodeSet, form); batchDone <- err }()
		var batchPid uint32
		testwait.Eventually(t, "the reconcile batch to be held or to queue behind the writer", func() bool {
			select {
			case batchPid = <-held.held:
				return true
			default:
				return anyBlockedBy(t, database, writer.pid)
			}
		})
		writerDone := make(chan error, 1)
		go func() { writerDone <- commitVector(ctx, writer.tx, "comment_block", a, 4343) }()
		if !control {
			testwait.Eventually(t, "the writer to queue behind the reconcile batch", func() bool { return blockedBy(t, database, writer.pid, batchPid) })
			close(held.release)
		}
		var batchErr, writerErr error
		if control {
			select {
			case batchErr = <-batchDone:
				writerErr = testwait.Receive(t, "the writer", writerDone)
			case writerErr = <-writerDone:
				close(held.release)
				batchErr = testwait.Receive(t, "the reconcile batch", batchDone)
			}
		} else {
			batchErr = testwait.Receive(t, "the reconcile batch", batchDone)
			writerErr = testwait.Receive(t, "the writer", writerDone)
		}
		if writerErr == nil {
			writerErr = writer.tx.Commit(ctx)
		}
		deadlocked := isSQLState(batchErr, "40P01") || isSQLState(writerErr, "40P01")
		switch {
		case !control && (batchErr != nil || writerErr != nil):
			t.Errorf("the reconcile batch answered %v and the writer %v; want both committed", batchErr, writerErr)
		case !control:
			if !codeIsVector(t, database, "comment_block", b, 4242) || !codeIsVector(t, database, "comment_block", a, 4343) {
				t.Error("after both committed, A's or B's code is not the writer's vector")
			}
			requireMeaningCodesTrue(t, database, currentMeaningCodeSet, "after the reconcile batch and the writer")
		case control && !deadlocked:
			t.Errorf("control: reconcile without skip locked answered %v and the writer %v; the control needs a deadlock (40P01)", batchErr, writerErr)
		default:
			t.Logf("control: reconcile without skip locked answered %v and the writer %v", batchErr, writerErr)
		}
	}
}

// One fill batch costs one bounded descent of embeddings_pkey from the cursor, at the start of a
// kind and in the middle of it: the span is read through the key in order, keyed by the cursor
// bound as values, taking no more keys than the batch, and the batch's rows are each probed once
// through the same key. So a late batch never walks the rows every batch before it took. The plan
// is read as Postgres runs it, and planned without the cursor's values, the generic plan pgx may
// settle on.
//
// Negative control: the batch with its cursor joined from the registry in a CTE, as a single
// statement over the cursor row would read it, reads embeddings past the batch or reads the CTE
// once a row.
func TestTheMeaningCodesFillBatchReadsOneBoundedIndexScan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	seedMeaningWindows(t, database, "PLAN", 2000, 2000)
	execMeaning(t, database.Pool, `analyze embeddings`)
	// Four thousand windows are few enough that Postgres reads every row past a cursor by a bitmap
	// of the key and sorts them, or reads the whole table, for a batch of 500, where a deployment's
	// millions are not: so each read is named by the index it takes in order, as the embeddings
	// project_key fill's plan test reads its batch (fillPlanSettings).
	settings := []string{"set local enable_seqscan = off", "set local enable_bitmapscan = off"}
	keys := explaintest.NewIndexKeys(database.Pool)
	var middle string
	if err := database.Pool.QueryRow(ctx, `select id from embeddings where kind = 'comment_block' order by id offset 1000 limit 1`).Scan(&middle); err != nil {
		t.Fatal(err)
	}
	// bounded is whether a read of embeddings is one descent taking at most a batch of rows, or a
	// probe of one row at most for each of a batch's keys.
	bounded := func(read explaintest.Node) bool {
		return read.Index == "embeddings_pkey" &&
			((read.Loops <= 1 && read.Rows <= MeaningCodesFillBatch) || (read.Loops <= MeaningCodesFillBatch && read.Rows <= 1))
	}
	for _, at := range []struct{ what, after string }{{"the start of the comments", ""}, {"the middle of the comments", middle}} {
		statement, args := meaningCodesBatchSQL(MeaningCodesPhaseFill, currentMeaningCodeSet, MeaningCodeComment, at.after)
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement, settings, args...)
		subject := "the fill batch at " + at.what
		reads := embeddingsBatchReads(t, plan)
		if len(reads) < 2 {
			t.Fatalf("%s reads embeddings in %d scans; want the span's and the batch's:\n%s", subject, len(reads), plan)
		}
		for _, read := range reads {
			if !bounded(read) {
				t.Errorf("%s reads embeddings by %s; want one descent of its key taking at most %d rows, or one probe a key:\n%s", subject, read, MeaningCodesFillBatch, plan)
			}
		}
		keys.RequireIndexKeyed(t, plan, "embeddings_pkey", subject, explaintest.CondOptional)

		control := strings.NewReplacer(
			"with span as materialized (", "with cursor as (select kind, id from meaning_codes_sets where suffix = '' for update), span as materialized (",
			"select e.id from public.embeddings e\n", "select e.id from public.embeddings e, cursor\n",
			"e.kind = $1 and e.id > $2 order by e.id limit $3",
			"(e.kind, e.id) > (cursor.kind, cursor.id) and $2::text is not null order by e.kind, e.id limit $3",
		).Replace(statement)
		if control == statement {
			t.Fatal("the control's replacements found nothing to replace in the batch statement")
		}
		execMeaning(t, database.Pool, `update meaning_codes_sets set kind = 'comment_block', id = $1 where suffix = ''`, at.after)
		controlPlan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, control, settings, args...)
		unbounded := false
		for _, read := range embeddingsBatchReads(t, controlPlan) {
			if !bounded(read) {
				unbounded = true
				t.Logf("control at %s: reads embeddings by %s, %.0f rows %.0f times", at.what, read, read.Rows, read.Loops)
			}
		}
		rescanned := slices.ContainsFunc(explaintest.Nodes(t, controlPlan), func(node explaintest.Node) bool {
			return node.Type == "CTE Scan" && node.CTE == "cursor" && node.Loops > 1
		})
		if !unbounded && !rescanned {
			t.Errorf("the batch with its cursor in a CTE reads embeddings as boundedly at %s, so this test's control proves nothing:\n%s", at.what, controlPlan)
		}
	}

	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	statement, _ := meaningCodesBatchSQL(MeaningCodesPhaseFill, currentMeaningCodeSet, MeaningCodeComment, "")
	generic := explaintest.GenericPlan(t, ctx, conn, "meaning_codes_fill_batch", statement,
		[]string{"text", "text", "int"}, []string{"'comment_block'", "'" + middle + "'", strconv.Itoa(MeaningCodesFillBatch)}, settings...)
	keyed := slices.ContainsFunc(explaintest.IndexScans(t, generic), func(scan explaintest.IndexScan) bool {
		return scan.Index == "embeddings_pkey" && strings.Contains(scan.Cond, ">")
	})
	if !keyed {
		t.Errorf("the fill batch planned without its cursor reads embeddings under no condition bounding it below:\n%s", generic)
	}
}

// embeddingsBatchReads is every node of plan that reads embeddings itself.
func embeddingsBatchReads(t *testing.T, plan json.RawMessage) []explaintest.Node {
	t.Helper()
	var reads []explaintest.Node
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "embeddings" && strings.HasSuffix(node.Type, "Scan") {
			reads = append(reads, node)
		}
	}
	return reads
}

// The fill paces on the write-ahead log a batch makes, and a batch's log is not all written when
// its statement ends: the commit, and what the statements after the batch's write add before it,
// come after. So the fill reads the log's insert position before the batch's transaction begins and
// after it commits.
//
// Negative control: the same position read inside the batch's transaction, after its statement
// and before its commit, reports less than the batch made.
func TestTheFillMeasuresWalAfterCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	seedMeaningWindows(t, database, "WALS", 400, 100)
	uncodeMeaningWindows(t, database)
	var start string
	var inside int64
	form := meaningCodesFill{
		walStart: func(lsn string) { start = lsn },
		meaningCodesFillBetween: func(ctx context.Context, tx pgx.Tx, _ string, _ []string) {
			if err := tx.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, start).Scan(&inside); err != nil {
				panic(err)
			}
		},
	}
	progress, err := database.fillMeaningCodes(ctx, currentMeaningCodeSet, form)
	if err != nil {
		t.Fatal(err)
	}
	if progress.Coded != 400 {
		t.Fatalf("the batch coded %d windows; want 400", progress.Coded)
	}
	if progress.WALBytes <= 0 {
		t.Fatalf("the batch measured %d bytes of write-ahead log", progress.WALBytes)
	}
	if inside >= progress.WALBytes {
		t.Errorf("the reading inside the batch's transaction, %d bytes, is not below the measurement after its commit, %d; the control proves nothing", inside, progress.WALBytes)
	}
	t.Logf("the batch measured %d bytes after its commit; the control's reading before the commit, %d bytes", progress.WALBytes, inside)
}

func md5Sum(s string) [md5.Size]byte {
	return md5.Sum([]byte(s))
}

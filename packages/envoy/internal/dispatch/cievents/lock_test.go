package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// rawOf is msg as the stream holds it, as ApplyBatch takes it.
func rawOf(t *testing.T, msg Message) Raw {
	t.Helper()
	data, err := json.Marshal(msg.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	return Raw{Subject: msg.Subject, Data: data, StreamEpoch: msg.StreamEpoch, StreamSeq: msg.StreamSeq, PublishedAt: msg.PublishedAt}
}

// Two batches that apply the same two check runs in opposite orders, in two transactions at once,
// never deadlock: the check_run handler's Lock takes both runs' rows in check_run_id order before
// either batch's first savepoint (plan W2-E1 Step 3). Each batch's handler waits after its first
// message until the other batch has applied its own first message, or three seconds, so without
// the lock each transaction holds one run and waits for the other's: the control, with the lock
// left out, ends one of them with Postgres's deadlock (SQLSTATE 40P01). Mutant: no Lock (the
// first case deadlocks; fails).
func TestTwoBatchesSharingRunsInOppositeOrdersNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		lock bool
	}{{"with the batch lock", true}, {"without it, the control", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := testPool(t)
			a, b := newTestRun(9101), newTestRun(9102)
			insertRun(t, pool, a, 1)
			insertRun(t, pool, b, 2)
			body := func(run testRun, seq uint64) Raw {
				return rawOf(t, delivery(t, recorded(t, "completed", run, nil), seq))
			}

			var arrivals atomic.Int32
			both := make(chan struct{})
			handler := CheckRunHandler()
			if !tc.lock {
				handler.Lock = nil
			}
			applyRun := handler.Apply
			handler.Apply = func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
				applied, err := applyRun(ctx, tx, msg)
				if msg.ID == "delivery-10" || msg.ID == "delivery-20" {
					if arrivals.Add(1) == 2 {
						close(both)
					}
					select {
					case <-both:
					case <-time.After(3 * time.Second):
					}
				}
				return applied, err
			}
			registry := NewRegistry(handler)

			errs := make(chan error, 2)
			run := func(batch []Raw) {
				tx, err := pool.Begin(ctx)
				if err != nil {
					errs <- err
					return
				}
				if _, err = ApplyBatch(ctx, tx, registry, batch); err == nil {
					err = tx.Commit(ctx)
				}
				_ = tx.Rollback(ctx)
				errs <- err
			}
			go run([]Raw{body(a, 10), body(b, 11)})
			go run([]Raw{body(b, 20), body(a, 21)})
			var deadlocks, others []error
			for range 2 {
				select {
				case err := <-errs:
					var pgErr *pgconn.PgError
					switch {
					case err == nil:
					case errors.As(err, &pgErr) && pgErr.Code == "40P01":
						deadlocks = append(deadlocks, err)
					default:
						others = append(others, err)
					}
				case <-time.After(30 * time.Second):
					t.Fatal("the two batches did not end within 30 s")
				}
			}
			if len(others) > 0 {
				t.Fatalf("the batches failed: %v", others)
			}
			if tc.lock && len(deadlocks) > 0 {
				t.Errorf("with the batch lock the two batches deadlocked: %v", deadlocks)
			}
			if !tc.lock && len(deadlocks) != 1 {
				t.Errorf("without the batch lock %d of the two batches deadlocked, want 1: the control shows nothing", len(deadlocks))
			}
		})
	}
}

// An answer applied alone and the parked answers a replay applies take their rows' locks in the
// batch's order (lockBatch) before any apply writes: the repair key rows (lockRepairKeys, sorted),
// then the check runs' rows. So neither deadlocks with an intake batch that applies answers of the
// same two runs in the opposite order. In each case one transaction applies its first answer and
// waits; the batch starts then, and each transaction's handler waits after its first answer until
// the other has applied its own first answer, or three seconds. Applied alone, the answer names a
// run the record does not hold yet, so no lock can take the run's row before the apply inserts it,
// and only the key row orders the two. Replayed, the parked answers (run B, then run A) left stubs
// of both runs, which the batch (A, then B) locks in id order. Each control runs its first
// transaction as the release before did, with no batch lock. Alone, the answer inserts run A and
// then waits for A's key row, which the batch holds while it waits to insert run A. Replayed, the
// replay holds run B and waits for run A, which the batch holds while it waits for run B. One
// transaction of each control ends with a deadlock (40P01) or a lock timeout. Mutants: ApplyAlone
// without lockBatch (M14) fails the first case; the replay without it (M15) fails the second.
func TestAnswersAppliedAloneOrReplayedBesideABatchInTheOppositeOrderNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		replay, control bool
	}{
		{"applied alone", false, false},
		{"applied alone without the batch lock, the control", false, true},
		{"replayed", true, false},
		{"replayed without the batch lock, the control", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := testPool(t)
			const runA, runB = int64(70000), int64(70001)
			answers := uint64(0)
			answer := func(run int64) (Raw, string) {
				answers++
				return keyRunAnswer(t, run, answers)
			}

			var arrivals atomic.Int32
			firstIn, both := make(chan struct{}), make(chan struct{})
			first := map[string]bool{}
			handler := CheckRunHandler()
			applyRun := handler.Apply
			handler.Apply = func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
				applied, err := applyRun(ctx, tx, msg)
				if first[msg.ID] {
					switch arrivals.Add(1) {
					case 1:
						close(firstIn)
					case 2:
						close(both)
					}
					select {
					case <-both:
					case <-time.After(3 * time.Second):
					}
				}
				return applied, err
			}
			registry := NewRegistry(handler)

			var opening, closing func() error
			if !tc.replay {
				alone, aloneID := answer(runA)
				other, otherID := answer(runB)
				again, _ := answer(runA)
				first[aloneID], first[otherID] = true, true
				opening = func() error {
					if tc.control {
						return commitIn(ctx, pool, func(tx pgx.Tx) error {
							return appliedWhole(applyOne(ctx, tx, registry, decodeRaw(alone), true))
						})
					}
					return applyAloneIn(ctx, pool, registry, alone)
				}
				closing = func() error { return applyBatchIn(ctx, pool, registry, other, again) }
			} else {
				parkedB, parkedBID := answer(runB)
				parkedA, _ := answer(runA)
				for i, r := range applyCommitted(t, pool, NewRegistry(), parkedB, parkedA) {
					if r.Parked != ParkedNoHandler {
						t.Fatalf("answer %d with no check_run handler = %+v, want parked no_handler", i, r)
					}
				}
				live, liveID := answer(runA)
				other, _ := answer(runB)
				first[parkedBID], first[liveID] = true, true
				replayer := NewReplayer(registry, func(context.Context, contracts.Envelope) error { return nil })
				due := time.Now().Add(time.Minute)
				opening = func() error {
					if tc.control {
						return commitIn(ctx, pool, func(tx pgx.Tx) error { return replayWithoutTheBatchLock(ctx, tx, replayer, due) })
					}
					_, err := replayer.Batch(ctx, pool, due)
					return err
				}
				closing = func() error { return applyBatchIn(ctx, pool, registry, live, other) }
			}

			errs := make(chan error, 2)
			go func() { errs <- opening() }()
			select {
			case <-firstIn:
			case err := <-errs:
				t.Fatalf("the first transaction ended before it applied its first answer: %v", err)
			case <-time.After(20 * time.Second):
				t.Fatal("the first transaction did not apply its first answer within 20 s")
			}
			go func() { errs <- closing() }()
			conflicts := lockConflictsOf(ctx, t, errs)
			if tc.control {
				if len(conflicts) == 0 {
					t.Error("without the batch lock neither transaction ended with a lock conflict: the control shows nothing")
				}
				return
			}
			if len(conflicts) > 0 {
				t.Errorf("answers %s beside a batch in the opposite order ended with a lock conflict: %v; want both transactions to commit",
					tc.name, conflicts)
			}
			var keys, parked int
			if err := pool.QueryRow(ctx, `select (select count(*) from ci_receipt_repairs where object_id in ($1, $2)),
				(select count(*) from ci_event_parked)`, runA, runB).Scan(&keys, &parked); err != nil {
				t.Fatal(err)
			}
			if keys != 2 || parked != 0 {
				t.Errorf("after both transactions the two runs have %d repair key rows and %d rows are parked, want 2 and 0", keys, parked)
			}
		})
	}
}

// An answer applied alone whose run a copy stores after the answer took its locks does not deadlock
// with a batch that applies another answer of the run. The alone transaction takes run 70000's key
// row, finds no row of the run to lock, and waits at the start of its apply; a copy then stores the
// run, and the batch starts. The batch waits for the key row before it locks the run's row, so once
// the alone apply goes on, it locks the run, commits, and the batch commits after it. Mutant:
// lockBatch that locks the handler rows before the key rows (M16): the batch locks the stored run
// and then waits for the key row, while the alone apply waits for the run (40P01).
func TestAnAnswerAppliedAloneWhoseRunIsStoredAfterItsLocksNeverDeadlocks(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	const run = int64(70000)
	alone, aloneID := keyRunAnswer(t, run, 1)
	other, _ := keyRunAnswer(t, run, 2)
	paused, release := make(chan uint32, 1), make(chan struct{})
	handler := CheckRunHandler()
	applyRun := handler.Apply
	handler.Apply = func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
		if msg.ID == aloneID {
			var pid uint32
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				return Applied{}, err
			}
			paused <- pid
			select {
			case <-release:
			case <-time.After(30 * time.Second):
			}
		}
		return applyRun(ctx, tx, msg)
	}
	registry := NewRegistry(handler)

	errs := make(chan error, 2)
	go func() { errs <- applyAloneIn(ctx, pool, registry, alone) }()
	var holder uint32
	select {
	case holder = <-paused:
	case err := <-errs:
		t.Fatalf("the alone transaction ended before its apply: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the alone transaction did not reach its apply within 20 s")
	}
	if _, err := pool.Exec(ctx, `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id,
			app_slug, check_suite_id, status, html_url, first_stored_at, first_delivery_at, last_delivery_at, last_message_at,
			stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, $3, 'build', 15368, 'github-actions', 900, 'in_progress', 'https://github.com/acme/app/runs/70000',
			$4, $4, $4, $4, 1, $5, 'delivery-copy')`, run, keyRepo, readerSHA, published(1), applyEpoch); err != nil {
		close(release)
		t.Fatalf("store run %d as its copy would: %v", run, err)
	}
	go func() { errs <- applyBatchIn(ctx, pool, registry, other) }()
	waited := blockedBy(ctx, pool, holder, 20*time.Second)
	close(release)
	conflicts := lockConflictsOf(ctx, t, errs)
	if len(conflicts) > 0 {
		t.Errorf("an answer applied alone whose run was stored after its locks and a batch ended with a lock conflict: %v; want both transactions to commit",
			conflicts)
	}
	if waited != nil {
		t.Errorf("the batch never waited on the alone transaction, so the order went untested: %v", waited)
	}
}

// keyRunAnswer is a 200 answer of check run run of the key rig's repository and head, read through
// copy 5 of applyEpoch with the dedicated receipt need, as the intake reads it, and its message id.
// n tells answers of one test apart.
func keyRunAnswer(t *testing.T, run int64, n uint64) (Raw, string) {
	t.Helper()
	envelope := contracts.GithubCIRepairEnvelope(contracts.RepairInput{Kind: contracts.GithubCheckRun, Repo: keyRepo,
		ObjectID: run, Need: receiptNeed, HeadSHA: readerSHA, Reason: contracts.RepairOverdue, Boundary: 5,
		BoundaryEpoch: applyEpoch, ReadAt: time.Now().UTC().Add(time.Duration(n) * time.Millisecond), Status: http.StatusOK,
		Phase: contracts.RepairPhaseObject, Body: json.RawMessage(runBody(run))})
	return envelopeRaw(t, envelope, applyEpoch+100, n), envelope.SourceEventID
}

func commitIn(ctx context.Context, pool *store.Pool, apply func(tx pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := apply(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func appliedWhole(result Result, err error) error {
	if err == nil && (result.Parked != "" || result.Refused != "") {
		err = fmt.Errorf("the answer was parked or refused: %+v", result)
	}
	return err
}

func applyAloneIn(ctx context.Context, pool *store.Pool, registry *Registry, raw Raw) error {
	return commitIn(ctx, pool, func(tx pgx.Tx) error { return appliedWhole(ApplyAlone(ctx, tx, registry, raw)) })
}

func applyBatchIn(ctx context.Context, pool *store.Pool, registry *Registry, raws ...Raw) error {
	return commitIn(ctx, pool, func(tx pgx.Tx) error {
		results, err := ApplyBatch(ctx, tx, registry, raws)
		for _, r := range results {
			if err == nil {
				err = appliedWhole(r, nil)
			}
		}
		return err
	})
}

// lockConflictsOf reads the two transactions' ends from errs, each within 30 s, and returns the
// lock conflicts among them (lockConflict); any other error fails the test.
func lockConflictsOf(ctx context.Context, t *testing.T, errs <-chan error) []error {
	t.Helper()
	var conflicts, others []error
	for range 2 {
		select {
		case err := <-errs:
			switch {
			case err == nil:
			case lockConflict(ctx, err):
				conflicts = append(conflicts, err)
			default:
				others = append(others, err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the two transactions did not end within 30 s")
		}
	}
	if len(others) > 0 {
		t.Fatalf("the transactions failed: %v", others)
	}
	return conflicts
}

// replayWithoutTheBatchLock replays the due parked rows in tx as Replayer.Batch does, but takes no
// lock before their applies, as the release before's replay did.
func replayWithoutTheBatchLock(ctx context.Context, tx pgx.Tx, r *Replayer, now time.Time) error {
	parked, err := dueRows(ctx, tx, r.registry.Kinds(), now)
	if err != nil {
		return err
	}
	outcome := ReplayOutcome{Applied: map[string]int{}}
	var applied []Applied
	for _, row := range parked {
		if _, err := r.replayRow(ctx, tx, row, now, &outcome, &applied); err != nil {
			return err
		}
	}
	return nil
}

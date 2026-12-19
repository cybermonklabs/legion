package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// meaningOwnerHold is a request's hold of LABL-1's meaning vector owner and its row, the row taken
// NOWAIT in the transaction's first round trip (HoldStep.AwaitingRows with a take).
func meaningOwnerHold() HoldStep {
	row := `select 1 from embeddings where kind = 'issue' and id = $1 for update`
	return HoldKeys(MeaningVectorOwnerKey("issue", "LABL-1")).AwaitingRows(row, row+` nowait`, "LABL-1")
}

// heldMeaningKeys counts the granted holds of LABL-1's meaning vector owner key other than pid's.
func heldMeaningKeys(t *testing.T, db *Store, pid uint32) int {
	t.Helper()
	var held int
	if err := db.Pool.QueryRow(context.Background(), `select count(*) from pg_locks where locktype = 'advisory' and granted
		and database = (select oid from pg_database where datname = current_database())
		and pid <> $1 and objsubid = 1 and classid = ((hashtextextended('meaning_vectors:issue/LABL-1', 0) >> 32) & 4294967295)::oid
		and objid = (hashtextextended('meaning_vectors:issue/LABL-1', 0) & 4294967295)::oid`, int32(pid)).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

// A request that holds LABL-1's meaning vector owner last waits for the fill's hold of it before
// its transaction begins: while the fill holds it 6 s, no transaction of the request is open past a
// try, the waiting request and the write carry different virtual transactions, and once the
// transaction ends no hold of the key is left. A context that ends during the wait, and a waiting
// backend that is terminated, each end the request and leave no hold.
func TestAMeaningVectorOwnerHeldLastWaitsBeforeItsTransactionAndEndsWithIt(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"commit", "cancel", "terminate"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedMeaningSource(t, db, false)
			holder := connectForTest(t, ctx, db)
			const key = `hashtextextended('meaning_vectors:issue/LABL-1', 0)`
			if _, err := holder.Exec(ctx, `select pg_advisory_lock(`+key+`)`); err != nil {
				t.Fatal(err)
			}
			stop := oldestTransaction(t, db, holder.PgConn().PID())
			requestCtx, cancel := context.WithCancel(WithHoldApplicationName(ctx, "meaning-owner-request"))
			defer cancel()
			type begun struct {
				tx  pgx.Tx
				err error
			}
			began := make(chan begun, 1)
			go func() {
				tx, err := db.Pool.BeginHolding(requestCtx, pgx.TxOptions{}, HoldOwners(IssueOwner("LABL-1")), meaningOwnerHold())
				began <- begun{tx, err}
			}()
			var waitingPID uint32
			var waitingVXID string
			testwait.Eventually(t, "the request to wait for the owner key before its transaction", func() bool {
				err := db.Pool.QueryRow(ctx, `select a.pid, l.virtualtransaction from pg_stat_activity a join pg_locks l on l.pid = a.pid
					where a.application_name = 'meaning-owner-request' and a.datname = current_database() and not l.granted and l.locktype = 'advisory'`).Scan(&waitingPID, &waitingVXID)
				return err == nil
			})
			switch end {
			case "cancel":
				cancel()
				got := testwait.Receive(t, "the cancelled request", began)
				stop()
				if !errors.Is(got.err, context.Canceled) {
					t.Fatalf("the cancelled request answered %v, want its context's end", got.err)
				}
			case "terminate":
				if _, err := db.Pool.Exec(ctx, `select pg_terminate_backend($1)`, int32(waitingPID)); err != nil {
					t.Fatal(err)
				}
				got := testwait.Receive(t, "the request whose backend was terminated", began)
				stop()
				if got.err == nil {
					t.Fatal("the request whose waiting backend was terminated began its transaction")
				}
			default:
				testwait.Span(t, meaningHold, "the holder keeps the owner's key this long, past a transaction's bound, the stimulus the request's transaction is measured against; nothing of the request shows the hold has lasted it")
				if _, err := holder.Exec(ctx, `select pg_advisory_unlock(`+key+`)`); err != nil {
					t.Fatal(err)
				}
				got := testwait.Receive(t, "the request once the key is free", began)
				if got.err != nil {
					t.Fatalf("the request: %v", got.err)
				}
				if _, err := got.tx.Exec(ctx, `update embeddings set model = 'second' where kind = 'issue' and id = 'LABL-1'`); err != nil {
					t.Fatalf("the request's write: %v", err)
				}
				var writeVXID string
				if err := got.tx.QueryRow(ctx, `select virtualtransaction from pg_locks where pid = pg_backend_pid() and locktype = 'virtualxid'`).Scan(&writeVXID); err != nil {
					t.Fatal(err)
				}
				if writeVXID == waitingVXID {
					t.Errorf("the request's write and its wait share the virtual transaction %s, want the wait outside the transaction", writeVXID)
				}
				if err := got.tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if oldest := stop(); oldest >= 5*time.Second {
					t.Errorf("a transaction of the request stayed open %s while the key was held %s", oldest, meaningHold)
				}
			}
			testwait.Eventually(t, "no hold of the key but the holder's", func() bool { return heldMeaningKeys(t, db, holder.PgConn().PID()) == 0 })
		})
	}
}

// A request that holds LABL-1's meaning vector owner and its row waits outside its transaction for
// a row an owner repair of the build before 20261215120225 holds FOR SHARE, and begins once it is
// free: no transaction of the request stays open while the repair holds the row 6 s.
func TestAMeaningVectorOwnerHoldWaitsOutsideItsTransactionForAnEarlierRepairsRow(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedMeaningSource(t, db, false)
	holder := connectForTest(t, ctx, db)
	if _, err := holder.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select 1 from embeddings where kind = 'issue' and id = 'LABL-1' for share nowait`); err != nil {
		t.Fatal(err)
	}
	requireNoTransactionPastFiveSeconds(t, db, holder, `rollback`, func(ctx context.Context) error {
		tx, err := db.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldOwners(IssueOwner("LABL-1")), meaningOwnerHold())
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update embeddings set model = 'second' where kind = 'issue' and id = 'LABL-1'`); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	})
}

// The owner repair tries its owner's key exclusively: where a writer holds it shared, or the fill
// exclusively, the repair leaves the owner queued at once with no lock request left waiting, and
// repairs it once the key is free.
func TestTheOwnerRepairLeavesAnOwnerWhoseKeyIsHeldQueuedWithoutWaiting(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"pg_advisory_lock_shared", "pg_advisory_lock"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedMeaningSource(t, db, false)
			execFixture(t, ctx, db, "queue LABL-1's repair", `delete from meaning_vectors_owner_repairs;
				insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at) values ('issue', 'LABL-1', clock_timestamp() - interval '1 minute')`)
			holder := connectForTest(t, ctx, db)
			const key = `hashtextextended('meaning_vectors:issue/LABL-1', 0)`
			if _, err := holder.Exec(ctx, `select `+mode+`(`+key+`)`); err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 10, DefaultMeaningVectorOwnerRepairCopies); err != nil || n != 0 {
				t.Fatalf("the repair beside the held key repaired %d, %v; want none", n, err)
			}
			if took := time.Since(started); took > time.Second {
				t.Errorf("the repair beside the held key took %s, want no wait", took)
			}
			if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where kind = 'issue' and owner_id = 'LABL-1'`); n != 1 {
				t.Fatalf("the repair beside the held key left %d entries, want the one", n)
			}
			unlock := `select pg_advisory_unlock(` + key + `)`
			if mode == "pg_advisory_lock_shared" {
				unlock = `select pg_advisory_unlock_shared(` + key + `)`
			}
			if _, err := holder.Exec(ctx, unlock); err != nil {
				t.Fatal(err)
			}
			if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 10, DefaultMeaningVectorOwnerRepairCopies); err != nil || n != 1 {
				t.Fatalf("the repair once the key is free repaired %d, %v; want LABL-1", n, err)
			}
		})
	}
}

// The attach takes its locks without waiting: beside a reader of the default partition it answers
// at once, no backend queues behind the reader meanwhile, it attaches nothing, leaves no table,
// and attaches once the reader is gone.
func TestTheMeaningVectorAttachTakesItsLocksWithoutWaiting(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "seed a project with no partition", `insert into projects (key, name, default_assignee) values ('MVTRY', 'Try', 'alice@d.example')`)
	holder := connectForTest(t, ctx, db)
	if _, err := holder.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select 1 from public.meaning_vectors_default limit 1`); err != nil {
		t.Fatal(err)
	}
	queued := make(chan bool, 1)
	stop := make(chan struct{})
	go func() {
		seen := false
		defer func() { queued <- seen }()
		for {
			var blocked bool
			if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
				where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, int32(holder.PgConn().PID())).Scan(&blocked); err == nil && blocked {
				seen = true
			}
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	started := time.Now()
	err := db.EnsureMeaningVectorPartitions(ctx)
	close(stop)
	if err != nil {
		t.Fatalf("the attach beside a reader: %v", err)
	}
	if took := time.Since(started); took > time.Second {
		t.Errorf("the attach beside a reader took %s, want no wait", took)
	}
	if <-queued {
		t.Errorf("a backend queued behind the reader of the default partition during the attach, want none")
	}
	var child bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors_p_mvtry') is not null`).Scan(&child); err != nil || child {
		t.Fatalf("the refused attach left its table: %t, %v", child, err)
	}
	if _, err := holder.Exec(ctx, `rollback`); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_inherits where inhrelid = to_regclass('public.meaning_vectors_p_mvtry'))`).Scan(&attached); err != nil || !attached {
		t.Fatalf("the attach once the reader was gone attached %t, %v", attached, err)
	}
}

// A fill batch beside an operator's update of its progress row yields at once.
func TestTheMeaningVectorFillYieldsAtOnceToItsHeldProgressRow(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "run the fill", `update meaning_vectors_fill set kind = 'issue', id = '', done = false, paused = false, requires_backup = false`)
	holder := connectForTest(t, ctx, db)
	if _, err := holder.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select 1 from meaning_vectors_fill for update`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if _, err := db.FillMeaningVectorsBatch(ctx, 200); !errors.Is(err, ErrMeaningVectorsFillPaused) || !IsLockNotAvailable(err) {
		t.Fatalf("the batch beside the held row answered %v, want a yield with 55P03", err)
	}
	if took := time.Since(started); took > time.Second {
		t.Errorf("the batch beside the held row took %s, want no wait", took)
	}
}

// A statement's own try of a meaning vector owner key holds the key in shared mode to its
// transaction's end, so the vector trigger's request of it is granted at once under the queue's
// 1 ms lock_timeout, even while an exclusive request of the key waits behind another writer's
// hold. The control writes without the try: the trigger's request then queues behind the waiting
// exclusive one, and the 1 ms bound refuses it.
func TestAStatementsOwnTryLetsItsVectorTriggerTakeTheKeyUnderAOneMillisecondBound(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		name := "the statement tries the key"
		if control {
			name = "control: no try"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedMeaningSource(t, db, false)
			const key = `hashtextextended('meaning_vectors:issue/LABL-1', 0)`
			writer := connectForTest(t, ctx, db)
			if _, err := writer.Exec(ctx, `select pg_advisory_lock_shared(`+key+`)`); err != nil {
				t.Fatal(err)
			}
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `set local lock_timeout = '1ms'`); err != nil {
				t.Fatal(err)
			}
			if !control {
				var held bool
				if err := tx.QueryRow(ctx, `select `+MeaningVectorOwnerTry(`'issue'`, `'LABL-1'`)).Scan(&held); err != nil || !held {
					t.Fatalf("the statement's try took the key %t, %v; want it held", held, err)
				}
			}
			fill := connectForTest(t, ctx, db)
			fillPID := fill.PgConn().PID()
			waited := make(chan error, 1)
			go func() {
				_, err := fill.Exec(ctx, `select pg_advisory_lock(`+key+`)`)
				waited <- err
			}()
			testwait.Eventually(t, "the exclusive request to wait behind the writer's hold", func() bool {
				var blocked bool
				return db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, int32(writer.PgConn().PID()), int32(fillPID)).Scan(&blocked) == nil && blocked
			})
			_, err = tx.Exec(ctx, `update embeddings set model = 'second' where kind = 'issue' and id = 'LABL-1'`)
			if control {
				if !IsLockNotAvailable(err) {
					t.Fatalf("control: the write without the try answered %v, want its trigger's request refused at 1 ms (55P03)", err)
				}
			} else if err != nil {
				t.Fatalf("the write after the statement's try: %v", err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Exec(ctx, `select pg_advisory_unlock_shared(`+key+`)`); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the exclusive request once the key is free", waited); err != nil {
				t.Fatal(err)
			}
			if _, err := fill.Exec(ctx, `select pg_advisory_unlock(`+key+`)`); err != nil {
				t.Fatal(err)
			}
		})
	}
}

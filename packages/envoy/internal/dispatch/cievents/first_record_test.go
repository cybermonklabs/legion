package cievents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ciRowKind struct {
	table, row string
	message    func(t *testing.T, n int64, sha string, seq uint64) Message
}

var ciRowKinds = []ciRowKind{
	{"ci_check_runs", "check_run_id = 9100 + $1", func(t *testing.T, n int64, sha string, seq uint64) Message {
		run := newTestRun(9100 + n)
		run.sha = sha
		return delivery(t, recorded(t, "completed", run, nil), seq)
	}},
	{"ci_check_suites", "check_suite_id = 9100 + $1", func(t *testing.T, n int64, sha string, seq uint64) Message {
		return newTestSuite(9100+n, sha, 1, stamp(int(seq))).delivery(t, seq)
	}},
	{"ci_commit_statuses", "context = 'ci/' || $1::bigint", func(t *testing.T, n int64, sha string, seq uint64) Message {
		return testStatus{sha, fmt.Sprintf("ci/%d", n), "success", int64(seq), stamp(int(seq)), nil}.delivery(t, seq)
	}},
	{"ci_workflow_jobs", "job_id = 9100 + $1", func(t *testing.T, n int64, sha string, seq uint64) Message {
		return jobDeliveryOf(t, 9100+n, 9200, 1, sha, "completed", stamp(int(seq)), seq)
	}},
	{"ci_workflow_runs", "run_id = 9100 + $1", func(t *testing.T, n int64, sha string, seq uint64) Message {
		return newTestAttempt(9100+n, 1, 9300+n, sha, stamp(int(seq))).delivery(t, seq)
	}},
}

func isDeadlocked(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.Code == "40P01"
}

// TestTheFirstRecordOfAHeadAndABatchOfItsRowsDoNotDeadlock: a batch can lock no row of a head that nothing has recorded. The
// record of such a head takes the lock on its commit alone and then writes every CI row of the commit. So it can hold a row
// that the batch waits for, or hold the commit while the batch inserts a row there. The control takes the rows without the
// commit's lock before them. The record reads the rows in their order in the table, so the row that the batch takes first is
// written again and comes last there.
func TestTheFirstRecordOfAHeadAndABatchOfItsRowsDoNotDeadlock(t *testing.T) {
	t.Parallel()
	for _, kind := range ciRowKinds {
		for _, inserts := range []bool{false, true} {
			for _, ordered := range []bool{true, false} {
				name := kind.table + map[bool]string{false: ", two stored rows", true: ", a new row after two stored ones"}[inserts] +
					map[bool]string{true: "", false: ", control: no lock on the commit first"}[ordered]
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					crossWithTheFirstRecord(t, kind, inserts, ordered)
				})
			}
		}
	}
}

func crossWithTheFirstRecord(t *testing.T, kind ciRowKind, inserts, ordered bool) {
	t.Helper()
	w, ctx, sha := newWorld(t), testwait.Context(t), headSHA(1)
	applyEach(t, w.pool, kind.message(t, 2, sha, 2), kind.message(t, 1, sha, 1))
	if tag, err := w.pool.Exec(ctx, `update `+kind.table+` set repo = repo where `+kind.row, int64(1)); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write the batch's first row again: %d rows, %v", tag.RowsAffected(), err)
	}
	messages := []Message{kind.message(t, 1, sha, 11), kind.message(t, 2, sha, 12)}
	if inserts {
		messages = append(messages, kind.message(t, 3, sha, 13))
	}
	begin := func(settings string) (pgx.Tx, uint32) {
		t.Helper()
		tx, err := w.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(ctx, settings); err != nil {
			t.Fatal(err)
		}
		return tx, tx.Conn().PgConn().PID()
	}
	holder, _ := begin(`select`)
	batch, batchPID := begin(`select`)
	record, recordPID := begin(`set local enable_indexscan = off; set local enable_indexonlyscan = off`)

	handler := testHandlers[messages[0].Kind]
	apply, rowsLocked, goOn := handler.Apply, make(chan struct{}), make(chan struct{})
	var first sync.Once
	handler.Apply = func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
		first.Do(func() {
			close(rowsLocked)
			<-goOn
		})
		return apply(ctx, tx, msg)
	}
	registry := NewRegistry(handler)
	raws := make([]Raw, len(messages))
	for index, message := range messages {
		raws[index] = rawOf(t, message)
	}
	write := func() error {
		if ordered {
			if _, err := ApplyBatch(ctx, batch, registry, raws); err != nil {
				return err
			}
			return batch.Commit(ctx)
		}
		if err := handler.Lock(ctx, batch, messages); err != nil {
			return err
		}
		for _, raw := range raws {
			if _, err := applyOne(ctx, batch, registry, decodeRaw(raw), false); err != nil {
				return err
			}
		}
		return batch.Commit(ctx)
	}
	start := func(tx pgx.Tx, run func() error) chan error {
		done := make(chan error, 1)
		go func() {
			err := run()
			_ = tx.Rollback(context.Background())
			done <- err
		}()
		return done
	}
	startRecord := func() chan error {
		return start(record, func() error {
			if _, err := record.Exec(ctx, `insert into pull_request_item_heads (repo, number, head_sha) values ($1, 1, $2)`, testRepo, sha); err != nil {
				return err
			}
			return record.Commit(ctx)
		})
	}
	var batchDone, recordDone chan error
	if inserts {
		batchDone = start(batch, write)
		select {
		case <-rowsLocked:
		case err := <-batchDone:
			t.Fatalf("the batch ended before it wrote a row: %v", err)
		}
	} else {
		close(goOn)
		if tag, err := holder.Exec(ctx, `select 1 from `+kind.table+` where `+kind.row+` for update`, int64(1)); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("hold the batch's first row: %d rows, %v", tag.RowsAffected(), err)
		}
		batchDone = start(batch, write)
		if err, ended := storetest.WaitForQueuedBehind(t, holder, batchPID, batchDone); ended {
			t.Fatalf("the batch ended while its first row was held: %v", err)
		}
	}
	recordDone = startRecord()
	if err, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: w.pool}, batchPID, recordPID, recordDone); ended {
		t.Fatalf("the record of the head ended before the batch, so the two did not cross: %v", err)
	}
	if inserts {
		close(goOn)
	} else if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	batchErr, recordErr := testwait.Receive(t, "the batch to end", batchDone), testwait.Receive(t, "the record of the head to end", recordDone)
	if !ordered {
		if isDeadlocked(batchErr) == isDeadlocked(recordErr) {
			t.Errorf("control: the batch ends with %v and the record with %v, want one of them deadlocked", batchErr, recordErr)
		}
		return
	}
	if batchErr != nil || recordErr != nil {
		t.Fatalf("the batch ends with %v and the record with %v, want both committed", batchErr, recordErr)
	}
	var rows, other int
	if err := w.pool.QueryRow(ctx, `select count(*), count(*) filter (where (r.target_project_keys, r.source_rule_required, r.words_unread)
			is distinct from (h.target_project_keys, h.source_rule_required, h.words_unread))
		from `+kind.table+` r, pull_request_item_heads h`).Scan(&rows, &other); err != nil || rows != len(messages) || other != 0 {
		t.Errorf("%d rows stand and %d hold other keys than their head (%v), want %d and none", rows, other, err, len(messages))
	}
}

// TestABatchTakesTheLocksOfItsCommitsInOneOrder: while the first lock is held, the batch holds none of the later ones, in
// whatever order its messages come.
func TestABatchTakesTheLocksOfItsCommitsInOneOrder(t *testing.T) {
	t.Parallel()
	w, ctx := newWorld(t), testwait.Context(t)
	var commits []string
	key := store.ValueLockKey("pull_request_item_heads", "sha")
	if err := w.pool.QueryRow(ctx, `select array_agg(sha order by `+key+`) from unnest($1::text[]) sha`,
		[]string{headSHA(1), headSHA(2), headSHA(3)}).Scan(&commits); err != nil {
		t.Fatal(err)
	}
	lock := func(take string) string {
		return fmt.Sprintf(`select `+take+`(%d, `+key+`) from (select $1::text) named(sha)`, store.ValueLockNamespace)
	}
	for _, order := range [][]int{{0, 1, 2}, {2, 1, 0}, {1, 2, 0}} {
		holder, err := w.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holder.Exec(ctx, lock("pg_advisory_xact_lock"), commits[0]); err != nil {
			t.Fatal(err)
		}
		tx, err := w.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var messages []Message
		for at, commit := range order {
			messages = append(messages, ciRowKinds[0].message(t, int64(at+1), commits[commit], uint64(at+1)))
		}
		batch := make([]decoded, len(messages))
		for index, message := range messages {
			batch[index] = decodeRaw(rawOf(t, message))
		}
		done := make(chan error, 1)
		go func() { done <- lockBatch(ctx, tx, NewRegistry(testHandlers[messages[0].Kind]), batch) }()
		if err, ended := storetest.WaitForQueuedBehind(t, holder, tx.Conn().PgConn().PID(), done); ended {
			t.Fatalf("the batch ended while its first commit was held: %v", err)
		}
		free := make([]bool, 0, 2)
		for _, commit := range commits[1:] {
			var got bool
			if err := holder.QueryRow(ctx, lock("pg_try_advisory_xact_lock"), commit).Scan(&got); err != nil {
				t.Fatal(err)
			}
			free = append(free, got)
		}
		if !slices.Equal(free, []bool{true, true}) {
			t.Errorf("messages in the order %v: while the batch waits for its first commit, the later ones are free: %v, want both", order, free)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the batch's locks", done); err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

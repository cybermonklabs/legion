package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
)

type stepRefusal struct{ step string }

func (r *stepRefusal) Error() string { return r.step + " refused the commit" }

// A transaction a request opens takes its steps before its COMMIT (BeforeCommit): the Legion
// fence's (WithFenceStep), then a request-write step (WithBeforeRequestWriteCommit), then the write
// check's (WithBeforeWriteCommit), then the keyed layer's commit mark (WithBeforeCommit), in that
// order whichever was set first. What clears a request's write check for other work clears that step
// with it. AsideFromRequest takes all of them off but the fence's step, so a write a request makes
// beside its own (api's insertRelatedChecks) is still fenced. A transaction that keeps the request's
// own books alone (docs.Service.admitConditionalEdit) takes the fence's step and no other, since its
// record holds no write, and one that began read-only takes none. A
// step's refusal rolls the transaction back before any COMMIT is sent: nothing it wrote is stored,
// no step after it runs, the caller's hold mark is cleared, and Commit answers a *BeforeCommitError
// through which errors.Is and errors.As find the step's own error. A transaction that has already
// failed takes none of them, and Commit answers pgx's rollback.
func TestTheFenceStepRunsBeforeTheCommitMark(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	if _, err := database.Pool.Exec(context.Background(), `
		create table seam_writes (n integer primary key);
		create table doc_conditional_edit_queue (n integer primary key)
	`); err != nil {
		t.Fatalf("create the tables the transactions write: %v", err)
	}
	var ran []string
	step := func(name string, refusal error) BeforeCommit {
		return func(_ context.Context, tx pgx.Tx) error {
			if status := TxStatus(tx); status != 'T' {
				t.Errorf("the %s step ran in a transaction whose status is %q, want T", name, status)
			}
			ran = append(ran, name)
			return refusal
		}
	}
	fenceRefusal, markRefusal := &stepRefusal{step: "the fence"}, &stepRefusal{step: "the mark"}
	requestRefusal := &stepRefusal{step: "the request write"}
	both := func(ctx context.Context, fence, mark error) context.Context {
		return WithBeforeCommit(WithFenceStep(ctx, step("fence", fence)), step("mark", mark))
	}
	three := func(ctx context.Context, request error) context.Context {
		return WithBeforeRequestWriteCommit(both(ctx, nil, nil), step("request write", request))
	}
	checkRefusal := &stepRefusal{step: "the write check"}
	four := func(ctx context.Context, check error) context.Context {
		return WithBeforeWriteCommit(WithBeforeWrite(three(ctx, nil), nil), step("write check", check))
	}
	tracked := poolguard.WithTransactionTracking(context.Background())
	for n, row := range []struct {
		name    string
		ctx     context.Context
		books   bool
		reads   bool
		failed  bool
		ran     []string
		refusal error
	}{
		{name: "both steps", ctx: both(context.Background(), nil, nil), ran: []string{"fence", "mark"}},
		{name: "both steps on a tracked request", ctx: both(tracked, nil, nil), ran: []string{"fence", "mark"}},
		{
			name: "the mark set before the fence's step",
			ctx:  WithFenceStep(WithBeforeCommit(context.Background(), step("mark", nil)), step("fence", nil)),
			ran:  []string{"fence", "mark"},
		},
		{name: "the mark taken off", ctx: AsideFromRequest(both(context.Background(), nil, nil)), ran: []string{"fence"}},
		{name: "the fence's step refuses", ctx: both(tracked, fenceRefusal, nil), ran: []string{"fence"}, refusal: fenceRefusal},
		{
			name: "the fence's step refuses with the mark taken off",
			ctx:  AsideFromRequest(both(context.Background(), fenceRefusal, nil)), ran: []string{"fence"}, refusal: fenceRefusal,
		},
		{name: "the mark refuses", ctx: both(tracked, nil, markRefusal), ran: []string{"fence", "mark"}, refusal: markRefusal},
		{name: "a request-write step", ctx: three(tracked, nil), ran: []string{"fence", "request write", "mark"}},
		{
			name: "the request-write step refuses", ctx: three(tracked, requestRefusal),
			ran: []string{"fence", "request write"}, refusal: requestRefusal,
		},
		{name: "the request-write step and the mark taken off", ctx: AsideFromRequest(three(tracked, nil)), ran: []string{"fence"}},
		{name: "the request's own books alone", ctx: four(tracked, checkRefusal), books: true, ran: []string{"fence"}},
		{
			name: "the fence's step refuses the request's own books", ctx: both(tracked, fenceRefusal, nil), books: true,
			ran: []string{"fence"}, refusal: fenceRefusal,
		},
		{name: "a transaction that began read-only", ctx: three(tracked, requestRefusal), reads: true},
		{name: "a write check's step", ctx: four(tracked, nil), ran: []string{"fence", "request write", "write check", "mark"}},
		{name: "the write check's step refuses", ctx: four(tracked, checkRefusal), ran: []string{"fence", "request write", "write check"}, refusal: checkRefusal},
		{name: "the write check cleared", ctx: WithBeforeWrite(four(tracked, checkRefusal), nil), ran: []string{"fence", "request write", "mark"}},
		{name: "the write check taken off with the rest", ctx: AsideFromRequest(four(tracked, checkRefusal)), ran: []string{"fence"}},
		{name: "a transaction already failed", ctx: both(tracked, nil, nil), failed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ran = nil
			table := "seam_writes"
			if row.books {
				table = "doc_conditional_edit_queue"
			}
			statement := `insert into ` + table + ` (n) values ($1)`
			var options pgx.TxOptions
			if row.reads {
				statement, options.AccessMode = `select n from seam_writes where n = $1`, pgx.ReadOnly
			}
			tx, err := database.Pool.BeginTx(row.ctx, options)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(row.ctx, statement, n); err != nil {
				t.Fatalf("row %d: %v", n, err)
			}
			if row.failed {
				if _, err := tx.Exec(row.ctx, statement, n); err == nil {
					t.Fatalf("write row %d twice: no error, want the primary key's", n)
				}
			}
			err = tx.Commit(row.ctx)
			if !slices.Equal(ran, row.ran) {
				t.Errorf("the steps run before the commit: %q, want %q", ran, row.ran)
			}
			var rolledBack *BeforeCommitError
			switch {
			case row.failed:
				if !errors.Is(err, pgx.ErrTxCommitRollback) || errors.As(err, &rolledBack) {
					t.Errorf("the commit of a failed transaction answered %v, want pgx's rollback and no step's", err)
				}
			case row.refusal == nil:
				if err != nil {
					t.Errorf("the commit answered %v, want nil", err)
				}
			default:
				var refused *stepRefusal
				if !errors.As(err, &rolledBack) || rolledBack.Err != row.refusal {
					t.Errorf("the commit answered %#v, want a *BeforeCommitError holding %v", err, row.refusal)
				}
				if !errors.Is(err, row.refusal) || !errors.As(err, &refused) || refused != row.refusal {
					t.Errorf("the commit answered %v, through which errors.Is and errors.As do not find %v", err, row.refusal)
				}
				if err != nil && !strings.Contains(err.Error(), row.refusal.Error()) {
					t.Errorf("the commit's error reads %q, which does not name the step's %q", err, row.refusal)
				}
			}
			var stored bool
			if err := database.Pool.QueryRow(row.ctx, `select exists (select from `+table+` where n = $1)`, n).Scan(&stored); err != nil {
				t.Fatalf("read whether row %d is stored, after the transaction ended on the same context: %v", n, err)
			}
			if want := row.refusal == nil && !row.failed && !row.reads; stored != want {
				t.Errorf("row %d stored %v, want %v", n, stored, want)
			}
		})
	}
	ran = nil
	reading := four(tracked, checkRefusal)
	if err := pgx.BeginTxFunc(reading, database.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return tx.QueryRow(reading, `select 1`).Scan(new(int))
	}); err != nil || slices.Contains(ran, "write check") {
		t.Errorf("a read-only transaction ran %q and answered %v, want no write check and no error", ran, err)
	}
}

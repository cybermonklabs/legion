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
// fence's (WithFenceStep), then a request-write step (WithBeforeRequestWriteCommit), then the keyed
// layer's commit mark (WithBeforeCommit), in that order whichever was set first.
// WithoutBeforeCommit takes the request-write step and the mark off and leaves the fence's step, so
// a request's bookkeeping transaction (docs.Service.admitConditionalEdit, api's
// insertRelatedChecks) is still fenced, and the fence's step alone has the transaction wrapped. A
// refusal of a step whose statements all succeeded is handed to the call Commit's context carries
// (WithStepRefused) while the transaction still holds its locks, and then rolls the transaction back
// before any COMMIT is sent:
// nothing it wrote is stored, no step after it runs, the caller's hold mark is cleared, and Commit
// answers a *BeforeCommitError through which errors.Is and errors.As find the step's own
// error. A transaction that commits, or has already failed, hands nothing to that call; one that
// has already failed takes neither step, and Commit answers pgx's rollback.
func TestTheFenceStepRunsBeforeTheCommitMark(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	if _, err := database.Pool.Exec(context.Background(), `create table seam_writes (n integer primary key)`); err != nil {
		t.Fatalf("create the table the transactions write: %v", err)
	}
	var ran []string
	step := func(name string, refusal error) BeforeCommit {
		return func(_ context.Context, tx pgx.Tx) error {
			if status := tx.Conn().PgConn().TxStatus(); status != 'T' {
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
	tracked := poolguard.WithTransactionTracking(context.Background())
	for n, row := range []struct {
		name    string
		ctx     context.Context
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
		{name: "the mark taken off", ctx: WithoutBeforeCommit(both(context.Background(), nil, nil)), ran: []string{"fence"}},
		{name: "the fence's step refuses", ctx: both(tracked, fenceRefusal, nil), ran: []string{"fence"}, refusal: fenceRefusal},
		{
			name: "the fence's step refuses with the mark taken off",
			ctx:  WithoutBeforeCommit(both(context.Background(), fenceRefusal, nil)), ran: []string{"fence"}, refusal: fenceRefusal,
		},
		{name: "the mark refuses", ctx: both(tracked, nil, markRefusal), ran: []string{"fence", "mark"}, refusal: markRefusal},
		{name: "a request-write step", ctx: three(tracked, nil), ran: []string{"fence", "request write", "mark"}},
		{
			name: "the request-write step refuses", ctx: three(tracked, requestRefusal),
			ran: []string{"fence", "request write"}, refusal: requestRefusal,
		},
		{name: "the request-write step and the mark taken off", ctx: WithoutBeforeCommit(three(tracked, nil)), ran: []string{"fence"}},
		{name: "a transaction already failed", ctx: both(tracked, nil, nil), failed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ran = nil
			tx, err := database.Pool.Begin(row.ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			lock := int64(0x5345414d0000 + n)
			if _, err := tx.Exec(row.ctx, `select pg_advisory_xact_lock($1)`, lock); err != nil {
				t.Fatalf("take the transaction's lock: %v", err)
			}
			if _, err := tx.Exec(row.ctx, `insert into seam_writes (n) values ($1)`, n); err != nil {
				t.Fatalf("write row %d: %v", n, err)
			}
			if row.failed {
				if _, err := tx.Exec(row.ctx, `insert into seam_writes (n) values ($1)`, n); err == nil {
					t.Fatalf("write row %d twice: no error, want the primary key's", n)
				}
			}
			var handed []error
			var lockFree bool
			err = tx.Commit(WithStepRefused(row.ctx, func(refusal error) {
				handed = append(handed, refusal)
				if err := database.Pool.QueryRow(context.Background(), `select pg_try_advisory_xact_lock($1)`, lock).Scan(&lockFree); err != nil {
					t.Errorf("read the transaction's lock from another session: %v", err)
				}
			}))
			if !slices.Equal(ran, row.ran) {
				t.Errorf("the steps run before the commit: %q, want %q", ran, row.ran)
			}
			switch {
			case row.refusal == nil && len(handed) != 0:
				t.Errorf("the commit handed %v to the refusal's call, want nothing", handed)
			case row.refusal != nil && (len(handed) != 1 || handed[0] != row.refusal):
				t.Errorf("the commit handed %v to the refusal's call, want the step's own %v once", handed, row.refusal)
			case row.refusal != nil && lockFree:
				t.Errorf("the refusal's call ran once the transaction had let go of its lock, want it before the rollback")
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
			if err := database.Pool.QueryRow(row.ctx, `select exists (select from seam_writes where n = $1)`, n).Scan(&stored); err != nil {
				t.Fatalf("read whether row %d is stored, after the transaction ended on the same context: %v", n, err)
			}
			if want := row.refusal == nil && !row.failed; stored != want {
				t.Errorf("row %d stored %v, want %v", n, stored, want)
			}
		})
	}
}

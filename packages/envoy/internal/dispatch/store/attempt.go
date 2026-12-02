package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Attempt records effects and database refusals of one run of a write handler.
// Its methods may be called by concurrent work that shares the attempt.
type Attempt struct {
	mu       sync.Mutex
	durable  []string
	refusals []Refusal
	writes   int
	waits    []func(context.Context) error
	fault    atomic.Pointer[ConflictFault]
}

type attemptKey struct{}

// WithAttempt derives a context carrying a new attempt, independent of any parent attempt.
func WithAttempt(ctx context.Context) (context.Context, *Attempt) {
	a := new(Attempt)
	return context.WithValue(ctx, attemptKey{}, a), a
}

// AttemptFrom returns the attempt on ctx, or nil outside an attempt.
func AttemptFrom(ctx context.Context) *Attempt {
	a, _ := ctx.Value(attemptKey{}).(*Attempt)
	return a
}

// Durable reports whether any work prevents the attempt from running again, and why.
func (a *Attempt) Durable() (bool, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.durable) != 0, slices.Clone(a.durable)
}

func (a *Attempt) recordDurable(reason string) {
	if a != nil {
		a.mu.Lock()
		a.durable = append(a.durable, reason)
		a.mu.Unlock()
	}
}

// RecordLaunch records work handed off without waiting for it to finish.
func (a *Attempt) RecordLaunch(what string) { a.recordDurable("launch: " + what) }

// AddWait registers work the runner must wait for before running another attempt.
func (a *Attempt) AddWait(wait func(context.Context) error) {
	if a != nil {
		a.mu.Lock()
		a.waits = append(a.waits, wait)
		a.mu.Unlock()
	}
}

// Waits returns the recovery waits registered so far, in their registration order.
func (a *Attempt) Waits() []func(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.waits)
}

// WritingTransactions counts transactions that reached their first Write or Copy, even if they rolled back.
func (a *Attempt) WritingTransactions() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.writes
}

func (a *Attempt) beginWrite() int {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.writes++
	return a.writes
}

// RefusalPlace is the database API surface that received a conflict.
type RefusalPlace string

const (
	AtStatement RefusalPlace = "statement"
	AtBatchItem RefusalPlace = "batch item"
	AtRowRead   RefusalPlace = "row read"
	AtCommit    RefusalPlace = "commit"
)

// Refusal is a serialization failure or deadlock returned by PostgreSQL.
type Refusal struct {
	SQLState string
	Place    RefusalPlace
	cause    *pgconn.PgError
}

// Refusals returns the conflicts the attempt saw, in order of receipt.
func (a *Attempt) Refusals() []Refusal {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.refusals)
}

func (a *Attempt) refused(err error, place RefusalPlace) {
	if a == nil || err == nil {
		return
	}
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || (pg.Code != "40001" && pg.Code != "40P01") {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Scan, Rows.Err and Batch.Close can all return the same PostgreSQL answer.
	if !slices.ContainsFunc(a.refusals, func(r Refusal) bool { return r.cause == pg }) {
		a.refusals = append(a.refusals, Refusal{SQLState: pg.Code, Place: place, cause: pg})
	}
}

// ConflictPlace specifies when the private conflict hook asks PostgreSQL to raise an error.
type ConflictPlace string

const (
	BeforeFirstWrite ConflictPlace = "before_first_write"
	BeforeStatement  ConflictPlace = "before_statement"
	CommitConflict   ConflictPlace = "commit"
)

// ConflictFault asks PostgreSQL to refuse the first matching operation in an attempt.
// Transaction is one-based among writing transactions; zero means the first.
// Statement is required only for BeforeStatement, which matches the caller's original SQL.
type ConflictFault struct {
	SQLState    string
	Place       ConflictPlace
	Transaction int
	Statement   string
}

// SetConflictFault arms the attempt's private test seam. It rejects all but the two retryable SQLSTATEs.
func (a *Attempt) SetConflictFault(f ConflictFault) error {
	if f.SQLState != "40001" && f.SQLState != "40P01" {
		return errors.New("store: conflict fault needs SQLSTATE 40001 or 40P01")
	}
	if f.Transaction < 0 || (f.Place == BeforeStatement && f.Statement == "") {
		return errors.New("store: conflict fault needs a positive transaction ordinal or a statement fragment")
	}
	switch f.Place {
	case BeforeFirstWrite, BeforeStatement, CommitConflict:
	default:
		return errors.New("store: unknown conflict fault place")
	}
	if f.Transaction == 0 {
		f.Transaction = 1
	}
	a.fault.Store(&f)
	return nil
}

func (a *Attempt) hasFault() bool { return a != nil && a.fault.Load() != nil }

func (a *Attempt) takeFault(place ConflictPlace, ordinal int, sql string) string {
	if a == nil {
		return ""
	}
	fault := a.fault.Load()
	if fault == nil || fault.Place != place {
		return ""
	}
	if place == BeforeStatement {
		if !strings.Contains(sql, fault.Statement) {
			return ""
		}
	} else if ordinal != fault.Transaction {
		return ""
	}
	if a.fault.CompareAndSwap(fault, nil) {
		return fault.SQLState
	}
	return ""
}

const conflictComment = "/* dispatch conflict hook */"

func conflictSQL(state string) string {
	return conflictComment + " do $$ begin raise exception using errcode = '" + state + "'; end $$"
}

func armCommitConflict(ctx context.Context, tx pgx.Tx, state string) error {
	// The trigger is deferred, so INSERT succeeds and PostgreSQL itself refuses COMMIT.
	// A refusal rolls back the creation of these temporary objects along with the write.
	_, err := tx.Exec(ctx, `/* dispatch conflict hook */
		create temporary table dispatch_commit_conflict (armed boolean) on commit delete rows;
		create function pg_temp.dispatch_raise_commit_conflict() returns trigger language plpgsql as $$
		begin raise exception using errcode = '`+state+`'; end $$;
		create constraint trigger dispatch_commit_conflict after insert on dispatch_commit_conflict
		deferrable initially deferred for each row execute function pg_temp.dispatch_raise_commit_conflict();
		insert into dispatch_commit_conflict values (true)`, pgx.QueryExecModeSimpleProtocol)
	return err
}

//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

type attemptConflict struct {
	fault  atomic.Pointer[ConflictFault]
	fired  bool
	writes int
}

type transactionConflict struct{ ordinal int }

// ConflictPlace is where a ConflictFault strikes.
type ConflictPlace string

const (
	// BeforeFirstWrite raises the fault in place of the transaction's first write.
	BeforeFirstWrite ConflictPlace = "before_first_write"
	// BeforeStatement raises the fault in place of the first statement that holds the fault's fragment.
	BeforeStatement ConflictPlace = "before_statement"
	// CommitConflict has Postgres refuse the COMMIT.
	CommitConflict ConflictPlace = "commit"
)

// ConflictFault is a conflict that a test arms on an attempt. Transaction names the attempt's
// transaction that writes, counted from 1; zero names the first. Statement is BeforeStatement's
// fragment, which a statement on the Pool itself can hold too.
type ConflictFault struct {
	SQLState    string
	Place       ConflictPlace
	Transaction int
	Statement   string
}

// Validate refuses a fault that could strike nowhere.
func (f ConflictFault) Validate() error {
	switch {
	case !isConflict(SQLStateOf(f.SQLState)):
		return errors.New("sqlstate must be 40001 or 40P01")
	case f.Place != BeforeFirstWrite && f.Place != BeforeStatement && f.Place != CommitConflict:
		return errors.New("place must be before_first_write, before_statement or commit")
	case f.Transaction < 0 || (f.Place == BeforeStatement && f.Transaction != 0):
		return errors.New("transaction must be 1 or more, and before_statement takes none")
	case (f.Place == BeforeStatement) != (f.Statement != ""):
		return errors.New("before_statement needs the fragment of a statement, and no other place takes one")
	}
	return nil
}

// ArmConflict has the attempt meet fault once.
func (a *Attempt) ArmConflict(fault ConflictFault) error {
	if err := fault.Validate(); err != nil {
		return err
	}
	if fault.Transaction == 0 {
		fault.Transaction = 1
	}
	a.conflict.fault.Store(&fault)
	return nil
}

// ConflictFired is whether the armed fault struck.
func (a *Attempt) ConflictFired() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conflict.fired
}

// WritingTransactions is how many of the attempt's transactions sent a write.
func (a *Attempt) WritingTransactions() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conflict.writes
}

func (a *Attempt) beginWrite() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.conflict.writes++
	return a.conflict.writes
}

func (a *Attempt) strike(place ConflictPlace, transaction int, sql string) (sqlstate string) {
	if a == nil {
		return ""
	}
	fault := a.conflict.fault.Load()
	if fault == nil || fault.Place != place {
		return ""
	}
	if place == BeforeStatement {
		if !strings.Contains(sql, fault.Statement) {
			return ""
		}
	} else if fault.Transaction != transaction {
		return ""
	}
	if !a.conflict.fault.CompareAndSwap(fault, nil) {
		return ""
	}
	a.mu.Lock()
	a.conflict.fired = true
	a.mu.Unlock()
	return fault.SQLState
}

func (a *Attempt) faulted(sql string, args []any) (string, []any) {
	if sqlstate := a.strike(BeforeStatement, 0, sql); sqlstate != "" {
		return raiseConflict(sqlstate), nil
	}
	return sql, args
}

func (a *Attempt) faultedBatch(batch *pgx.Batch) *pgx.Batch {
	if a == nil || a.conflict.fault.Load() == nil {
		return batch
	}
	for i, item := range batch.QueuedQueries {
		if sqlstate := a.strike(BeforeStatement, 0, item.SQL); sqlstate != "" {
			return conflictingBatch(batch, i, sqlstate)
		}
	}
	return batch
}

func (s *transactionState) firstWrite() (sqlstate string) {
	if s.attempt == nil || s.conflict.ordinal != 0 || !s.holdsWrite() {
		return ""
	}
	s.conflict.ordinal = s.attempt.beginWrite()
	return s.attempt.strike(BeforeFirstWrite, s.conflict.ordinal, "")
}

func (s *transactionState) faulted(sql string, args []any) (string, []any) {
	if sqlstate := s.firstWrite(); sqlstate != "" {
		return raiseConflict(sqlstate), nil
	}
	return s.attempt.faulted(sql, args)
}

func (s *transactionState) faultedBatch(batch *pgx.Batch, classes []Class) *pgx.Batch {
	if sqlstate := s.firstWrite(); sqlstate != "" {
		batch = conflictingBatch(batch, slices.IndexFunc(classes, writesRows), sqlstate)
	}
	return s.attempt.faultedBatch(batch)
}

func (s *transactionState) faultCommit(ctx context.Context, wrote bool) error {
	if !wrote {
		return nil
	}
	sqlstate := s.attempt.strike(CommitConflict, s.conflict.ordinal, "")
	if sqlstate == "" {
		return nil
	}
	err := refuseCommit(ctx, s.root.inner, sqlstate)
	if err != nil {
		_ = s.root.inner.Rollback(ctx)
	}
	return err
}

func (t *classedTx) faultCopy(ctx context.Context) error {
	if sqlstate := t.state.firstWrite(); sqlstate != "" {
		return t.control(ctx, raiseConflict(sqlstate))
	}
	return nil
}

func conflictingBatch(batch *pgx.Batch, at int, sqlstate string) *pgx.Batch {
	items := slices.Clone(batch.QueuedQueries)
	items[at] = &pgx.QueuedQuery{SQL: raiseConflict(sqlstate), Fn: items[at].Fn}
	return &pgx.Batch{QueuedQueries: items}
}

const conflictHookComment = "/* dispatch conflict hook */ "

func raiseConflict(sqlstate string) string {
	return conflictHookComment + "do $$ begin raise exception using errcode = '" + sqlstate + "'; end $$"
}

func refuseCommit(ctx context.Context, tx pgx.Tx, sqlstate string) error {
	_, err := tx.Exec(ctx, conflictHookComment+`
		create temporary table dispatch_commit_conflict (armed boolean) on commit drop;
		create function pg_temp.dispatch_raise_commit_conflict() returns trigger language plpgsql as $$
		begin raise exception using errcode = '`+sqlstate+`'; end $$;
		create constraint trigger dispatch_commit_conflict after insert on dispatch_commit_conflict
		deferrable initially deferred for each row execute function pg_temp.dispatch_raise_commit_conflict();
		insert into dispatch_commit_conflict values (true)`, pgx.QueryExecModeSimpleProtocol)
	return err
}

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
	fired  atomic.Bool
	writes atomic.Int64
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
func (a *Attempt) ConflictFired() bool { return a.conflict.fired.Load() }

// WritingTransactions is how many of the attempt's transactions sent a write.
func (a *Attempt) WritingTransactions() int { return int(a.conflict.writes.Load()) }

func conflictsOf(a *Attempt) *attemptConflict {
	if a == nil {
		return &attemptConflict{}
	}
	return &a.conflict
}

func (c *attemptConflict) strike(place ConflictPlace, transaction int, sql string) (sqlstate string) {
	fault := c.fault.Load()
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
	if !c.fault.CompareAndSwap(fault, nil) {
		return ""
	}
	c.fired.Store(true)
	return fault.SQLState
}

func (c *attemptConflict) faulted(sql string, args []any) (string, []any) {
	if sqlstate := c.strike(BeforeStatement, 0, sql); sqlstate != "" {
		return raiseConflict(sqlstate), nil
	}
	return sql, args
}

func (c *attemptConflict) faultedBatch(batch *pgx.Batch) *pgx.Batch {
	if c.fault.Load() == nil {
		return batch
	}
	for i, item := range batch.QueuedQueries {
		if sqlstate := c.strike(BeforeStatement, 0, item.SQL); sqlstate != "" {
			return conflictingBatch(batch, i, sqlstate)
		}
	}
	return batch
}

func faultedOpening(ctx context.Context, batch *pgx.Batch) *pgx.Batch {
	return conflictsOf(AttemptFrom(ctx)).faultedBatch(batch)
}

func (c *transactionConflict) firstWrite(s *transactionState) (sqlstate string) {
	if s.attempt == nil || c.ordinal != 0 || !s.holdsWrite() {
		return ""
	}
	c.ordinal = int(s.attempt.conflict.writes.Add(1))
	return s.attempt.conflict.strike(BeforeFirstWrite, c.ordinal, "")
}

func (c *transactionConflict) faulted(s *transactionState, sql string, args []any) (string, []any) {
	if sqlstate := c.firstWrite(s); sqlstate != "" {
		return raiseConflict(sqlstate), nil
	}
	return conflictsOf(s.attempt).faulted(sql, args)
}

func (c *transactionConflict) faultedBatch(s *transactionState, batch *pgx.Batch, classes []Class) *pgx.Batch {
	if sqlstate := c.firstWrite(s); sqlstate != "" {
		batch = conflictingBatch(batch, slices.IndexFunc(classes, writesRows), sqlstate)
	}
	return conflictsOf(s.attempt).faultedBatch(batch)
}

func (c *transactionConflict) faultedCommit(s *transactionState, commit func(context.Context, bool) error) func(context.Context, bool) error {
	return func(ctx context.Context, wrote bool) error {
		if wrote {
			if sqlstate := conflictsOf(s.attempt).strike(CommitConflict, c.ordinal, ""); sqlstate != "" {
				if err := refuseCommit(ctx, s.root.inner, sqlstate); err != nil {
					_ = s.root.inner.Rollback(ctx)
					return err
				}
			}
		}
		return commit(ctx, wrote)
	}
}

func (c *transactionConflict) faultedCopy(s *transactionState, tx pgx.Tx) pgx.Tx {
	if sqlstate := c.firstWrite(s); sqlstate != "" {
		return conflictingCopy{Tx: tx, sqlstate: sqlstate}
	}
	return tx
}

type conflictingCopy struct {
	pgx.Tx
	sqlstate string
}

func (c conflictingCopy) CopyFrom(ctx context.Context, _ pgx.Identifier, _ []string, _ pgx.CopyFromSource) (int64, error) {
	_, err := c.Exec(ctx, raiseConflict(c.sqlstate))
	return 0, err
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

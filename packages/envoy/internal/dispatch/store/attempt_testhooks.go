//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
)

// attemptFaults is the conflict fault a test armed on an attempt (SetConflictFault) and whether
// the store has used it (ConflictFaultFired). The production build's is empty: no test arms a
// fault there, so no operation of an attempt is refused by one.
type attemptFaults struct {
	fault atomic.Pointer[ConflictFault]
	fired atomic.Bool
}

// ConflictFault asks PostgreSQL to refuse the first matching operation in an attempt.
// Transaction is one-based among writing transactions; zero means the first.
// BeforeStatement matches the caller's original SQL, including reads before the first write.
type ConflictFault struct {
	SQLState    string
	Place       ConflictPlace
	Transaction int
	Statement   string
}

// Validate checks that the fault can be armed by the private conflict hook.
func (f ConflictFault) Validate() error {
	if !sqlstate.SQLStateOf(f.SQLState).Is(pgerrcode.SerializationFailure, pgerrcode.DeadlockDetected) {
		return errors.New("store: conflict fault needs SQLSTATE " + pgerrcode.SerializationFailure + " or " + pgerrcode.DeadlockDetected)
	}
	if f.Transaction < 0 || (f.Place == BeforeStatement && f.Statement == "") {
		return errors.New("store: conflict fault needs a positive transaction ordinal or a statement fragment")
	}
	switch f.Place {
	case BeforeFirstWrite, BeforeStatement, CommitConflict:
	default:
		return errors.New("store: unknown conflict fault place")
	}
	return nil
}

// SetConflictFault validates and arms the attempt's private test seam.
func (a *Attempt) SetConflictFault(f ConflictFault) error {
	if err := f.Validate(); err != nil {
		return err
	}
	if f.Transaction == 0 {
		f.Transaction = 1
	}
	a.faults.fault.Store(&f)
	return nil
}

// ConflictFaultFired reports whether the store used the attempt's armed fault.
func (a *Attempt) ConflictFaultFired() bool { return a.faults.fired.Load() }

func (a *Attempt) hasFault() bool { return a != nil && a.faults.fault.Load() != nil }

func (a *Attempt) takeFault(place ConflictPlace, ordinal int, sql string) string {
	if a == nil {
		return ""
	}
	fault := a.faults.fault.Load()
	if fault == nil || fault.Place != place {
		return ""
	}
	if place == BeforeStatement {
		if !strings.Contains(sql, fault.Statement) {
			return ""
		}
		switch {
		case ordinal < 0:
			ordinal = a.WritingTransactions() + 1
		case ordinal == 0 && a.WritingTransactions() == 0:
			// A bare read before any writing transaction can meet a first-statement fault.
			ordinal = 1
		}
	}
	if ordinal != fault.Transaction {
		return ""
	}
	if a.faults.fault.CompareAndSwap(fault, nil) {
		a.faults.fired.Store(true)
		return fault.SQLState
	}
	return ""
}

const conflictComment = "/* dispatch conflict hook */"

// conflictSQL is the statement that makes PostgreSQL refuse with state in place of the caller's.
func conflictSQL(state string) string {
	return conflictComment + " do $$ begin raise exception using errcode = '" + state + "'; end $$"
}

// isConflictSQL answers whether sql is a conflictSQL statement, which no census observes.
func isConflictSQL(sql string) bool { return strings.HasPrefix(sql, conflictComment) }

func armCommitConflict(ctx context.Context, tx pgx.Tx, state string) error {
	// The trigger is deferred, so INSERT succeeds and PostgreSQL itself refuses COMMIT.
	// A refusal rolls back the creation of these temporary objects along with the write.
	_, err := tx.Exec(ctx, conflictComment+`
		create temporary table dispatch_commit_conflict (armed boolean) on commit delete rows;
		create function pg_temp.dispatch_raise_commit_conflict() returns trigger language plpgsql as $$
		begin raise exception using errcode = '`+state+`'; end $$;
		create constraint trigger dispatch_commit_conflict after insert on dispatch_commit_conflict
		deferrable initially deferred for each row execute function pg_temp.dispatch_raise_commit_conflict();
		insert into dispatch_commit_conflict values (true)`, pgx.QueryExecModeSimpleProtocol)
	return err
}

func replaceWithConflict(batch *pgx.Batch, index int, sqlstate string) {
	batch.QueuedQueries = slices.Clone(batch.QueuedQueries)
	batch.QueuedQueries[index] = &pgx.QueuedQuery{SQL: conflictSQL(sqlstate), Fn: batch.QueuedQueries[index].Fn}
}

// Launches returns the work handed off so far, in the order it was recorded.
func (a *Attempt) Launches() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.launches)
}

// AddWait registers work the runner must wait for before running another attempt.
func (a *Attempt) AddWait(wait func(context.Context) error) {
	if a != nil {
		a.mu.Lock()
		a.waits = append(a.waits, wait)
		a.mu.Unlock()
	}
}

// RoomRecoveries returns the failed rooms and the recovery times observed so far.
func (a *Attempt) RoomRecoveries() []RoomRecovery {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.roomRecoveries)
}

// WritingTransactions counts transactions that reached their first Write or Copy, even if they rolled back.
func (a *Attempt) WritingTransactions() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.writes
}

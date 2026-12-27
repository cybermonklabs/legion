package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type Attempt struct {
	mu             sync.Mutex
	durable        []string
	launches       []string
	refusals       []Refusal
	writes         int
	waits          []func(context.Context) error
	roomRecoveries []RoomRecovery
	fault          atomic.Pointer[ConflictFault]
	faultFired     atomic.Bool
}

type attemptKey struct{}

type roomWaitKey struct{}

func WithAttempt(ctx context.Context) (context.Context, *Attempt) {
	a := new(Attempt)
	return context.WithValue(ctx, attemptKey{}, a), a
}

func WithoutAttempt(ctx context.Context) context.Context {
	ctx = context.WithValue(withoutSessionLock(withoutCommitSteps(ctx)), attemptKey{}, (*Attempt)(nil))
	if aside, _ := ctx.Value(roomWaitKey{}).(*Attempt); aside != nil {
		ctx = context.WithValue(ctx, roomWaitKey{}, (*Attempt)(nil))
	}
	return ctx
}

func AsideFromAttempt(ctx context.Context) context.Context {
	request := RoomWaitAttempt(ctx)
	return context.WithValue(context.WithValue(withoutSessionLock(withoutCommitSteps(ctx)), attemptKey{}, (*Attempt)(nil)), roomWaitKey{}, request)
}

func AttemptFrom(ctx context.Context) *Attempt {
	a, _ := ctx.Value(attemptKey{}).(*Attempt)
	return a
}

func RoomWaitAttempt(ctx context.Context) *Attempt {
	if a := AttemptFrom(ctx); a != nil {
		return a
	}
	a, _ := ctx.Value(roomWaitKey{}).(*Attempt)
	return a
}

func (a *Attempt) MadeDurable() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.durable) != 0
}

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

func (a *Attempt) RecordDurable(reason string) { a.recordDurable(reason) }

func (a *Attempt) RecordLaunch(what string) {
	if a != nil {
		a.mu.Lock()
		a.launches = append(a.launches, what)
		a.durable = append(a.durable, "launch: "+what)
		a.mu.Unlock()
	}
}

func (a *Attempt) Launches() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.launches)
}

func (a *Attempt) AddWait(wait func(context.Context) error) {
	if a != nil {
		a.mu.Lock()
		a.waits = append(a.waits, wait)
		a.mu.Unlock()
	}
}

func (a *Attempt) Waits() []func(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.waits)
}

type RoomRecovery struct {
	ArtifactID  string     `json:"artifact_id"`
	Generation  uint64     `json:"generation"`
	FailedAt    time.Time  `json:"failed_at"`
	RecoveredAt *time.Time `json:"recovered_at,omitempty"`
}

func (a *Attempt) AddRoomWait(room RoomRecovery, wait func(context.Context) (time.Time, error)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, previous := range a.roomRecoveries {
		if previous.ArtifactID == room.ArtifactID && previous.Generation == room.Generation {
			return
		}
	}
	i := len(a.roomRecoveries)
	a.roomRecoveries = append(a.roomRecoveries, room)
	a.waits = append(a.waits, func(ctx context.Context) error {
		recovered, err := wait(ctx)
		if err == nil {
			a.mu.Lock()
			a.roomRecoveries[i].RecoveredAt = &recovered
			a.mu.Unlock()
		}
		return err
	})
}

func (a *Attempt) RoomRecoveries() []RoomRecovery {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.roomRecoveries)
}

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

type RefusalPlace string

const (
	AtStatement RefusalPlace = "statement"
	AtBatchItem RefusalPlace = "batch item"
	AtRowRead   RefusalPlace = "row read"
	AtCommit    RefusalPlace = "commit"
)

type Refusal struct {
	SQLState string       `json:"sqlstate"`
	Place    RefusalPlace `json:"place"`
	cause    *pgconn.PgError
}

func (a *Attempt) Refusals() []Refusal {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.refusals)
}

func (a *Attempt) RefusedWith(err error) bool {
	if a == nil {
		return false
	}
	pg := retryableConflict(err)
	if pg == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hasRefusalLocked(pg)
}

func retryableConflict(err error) *pgconn.PgError {
	if state := ReadSQLState(err); state.retryable() {
		return state.PgError()
	}
	return nil
}

func (s SQLState) retryable() bool {
	return s.Is(pgerrcode.SerializationFailure, pgerrcode.DeadlockDetected)
}

func (a *Attempt) hasRefusalLocked(pg *pgconn.PgError) bool {
	return slices.ContainsFunc(a.refusals, func(r Refusal) bool { return r.cause == pg })
}

func (a *Attempt) refused(err error, place RefusalPlace) {
	if a == nil || err == nil {
		return
	}
	pg := retryableConflict(err)
	if pg == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.hasRefusalLocked(pg) {
		a.refusals = append(a.refusals, Refusal{SQLState: pg.Code, Place: place, cause: pg})
	}
}

type ConflictPlace string

const (
	BeforeFirstWrite ConflictPlace = "before_first_write"
	BeforeStatement  ConflictPlace = "before_statement"
	CommitConflict   ConflictPlace = "commit"
)

type ConflictFault struct {
	SQLState    string
	Place       ConflictPlace
	Transaction int
	Statement   string
}

func (f ConflictFault) Validate() error {
	if !SQLStateOf(f.SQLState).retryable() {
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
	return nil
}

func (a *Attempt) SetConflictFault(f ConflictFault) error {
	if err := f.Validate(); err != nil {
		return err
	}
	if f.Transaction == 0 {
		f.Transaction = 1
	}
	a.fault.Store(&f)
	return nil
}

func (a *Attempt) ConflictFaultFired() bool { return a.faultFired.Load() }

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
		switch {
		case ordinal < 0:
			ordinal = a.WritingTransactions() + 1
		case ordinal == 0 && a.WritingTransactions() == 0:
			ordinal = 1
		}
	}
	if ordinal != fault.Transaction {
		return ""
	}
	if a.fault.CompareAndSwap(fault, nil) {
		a.faultFired.Store(true)
		return fault.SQLState
	}
	return ""
}

const conflictComment = "/* dispatch conflict hook */"

func conflictSQL(state string) string {
	return conflictComment + " do $$ begin raise exception using errcode = '" + state + "'; end $$"
}

func armCommitConflict(ctx context.Context, tx pgx.Tx, state string) error {
	_, err := tx.Exec(ctx, conflictComment+`
		create temporary table dispatch_commit_conflict (armed boolean) on commit delete rows;
		create function pg_temp.dispatch_raise_commit_conflict() returns trigger language plpgsql as $$
		begin raise exception using errcode = '`+state+`'; end $$;
		create constraint trigger dispatch_commit_conflict after insert on dispatch_commit_conflict
		deferrable initially deferred for each row execute function pg_temp.dispatch_raise_commit_conflict();
		insert into dispatch_commit_conflict values (true)`, pgx.QueryExecModeSimpleProtocol)
	return err
}

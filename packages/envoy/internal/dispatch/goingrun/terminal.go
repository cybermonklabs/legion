package goingrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const offerContinue = "continue"

// End is the worker's terminal result and the budget it spent under its lease.
type End struct {
	State, Reason string
	Offers        []string
	Used          Used
}

type recordKey struct{}

type recordLog struct {
	logger *slog.Logger
	build  string
}

// WithRecordLogger supplies the Dispatch server's logger and build for terminal run records.
func WithRecordLogger(ctx context.Context, logger *slog.Logger, build string) context.Context {
	return context.WithValue(ctx, recordKey{}, recordLog{logger, build})
}

func logRecord(ctx context.Context, record modelrun.Record) {
	log, _ := ctx.Value(recordKey{}).(recordLog)
	if log.logger == nil {
		log.logger = slog.Default()
	}
	record.Build = log.build
	modelrun.Log(log.logger, record)
}

// Stop ends the owner's run. An already terminal run stays unchanged, with no second frame or
// record. Wrong-owner, missing, and expired runs all return pgx.ErrNoRows.
func Stop(ctx context.Context, pool *store.Pool, id, login, reason string) error {
	return StopChecked(ctx, pool, id, login, reason, nil)
}

func StopChecked(ctx context.Context, pool *store.Pool, id, login, reason string, confirm func(context.Context, pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var state string
	if err := tx.QueryRow(ctx, `select r.state from going_runs r where `+visibleRun+` for no key update`, id, login, kept.Seconds()).Scan(&state); err != nil {
		return err
	}
	if Ended(state) {
		return nil
	}
	return commitEndChecked(ctx, tx, id, End{State: "stopped", Reason: reason}, confirm)
}

// Finish persists the worker's terminal state and end frame, but only under its live lease.
// confirm, where a caller gives one, runs under that lease's lock: a terminal reason carries the
// worker's own words, so a private worker's end is held to the same sources as any publication.
func Finish(ctx context.Context, pool *store.Pool, id, token string, end End, confirm func(context.Context, pgx.Tx) error) error {
	if !Ended(end.State) {
		return fmt.Errorf("invalid terminal state %q", end.State)
	}
	for _, offer := range end.Offers {
		if offer != offerContinue {
			return fmt.Errorf("invalid terminal offer %q", offer)
		}
	}
	var record modelrun.Record
	err := WithLeasedPublication(ctx, pool, id, token, func(tx pgx.Tx) error {
		if confirm != nil {
			if err := confirm(ctx, tx); err != nil {
				return err
			}
			if err := lockLease(ctx, tx, id, token); err != nil {
				return err
			}
		}
		var err error
		record, err = endRun(ctx, tx, id, end)
		return err
	})
	if err == nil {
		logRecord(ctx, record)
	}
	return err
}

type refusedPublication struct {
	err error
	end End
}

func (r refusedPublication) Error() string { return r.err.Error() }
func (r refusedPublication) Unwrap() error { return r.err }

// RefusePublication requests a server-owned end under the lease that admitted the publication.
func RefusePublication(err error, end End) error {
	return refusedPublication{err: err, end: end}
}

type publicationCheckKey struct{}

// WithPublicationCheck prepares the authority check against the original run, before proposed writes change its state or budget.
func WithPublicationCheck(ctx context.Context, prepare func(context.Context, pgx.Tx) (func(context.Context, pgx.Tx) error, error)) context.Context {
	return context.WithValue(ctx, publicationCheckKey{}, prepare)
}

// WithLeasedPublication guards a worker operation with its current lease and settles authoritative refusals.
func WithLeasedPublication(ctx context.Context, pool *store.Pool, id, token string, publish func(pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockLease(ctx, tx, id, token); err != nil {
		return err
	}
	return withPublicationLocked(ctx, tx, id, publish)
}

func withPublicationLocked(ctx context.Context, tx pgx.Tx, id string, publish func(pgx.Tx) error) error {
	publication, err := beginPublicationLocked(ctx, tx, id)
	if err != nil {
		return err
	}
	return publication.finish(ctx, publish(publication.Tx))
}

// Publication wraps a handler's proposed writes in a savepoint under its run lease.
type Publication struct {
	pgx.Tx
	lease    pgx.Tx
	run      string
	check    func(context.Context, pgx.Tx) error
	confirm  func(context.Context, pgx.Tx) error
	err      error
	finished bool
}

// BeginLeasedWrite holds the run lease outside the handler's savepoint so an
// authoritative refusal can settle even when the proposed writes roll back.
func BeginLeasedWrite(ctx context.Context, tx pgx.Tx, id, token string, confirm func(context.Context, pgx.Tx) error) (*Publication, error) {
	if err := lockLease(ctx, tx, id, token); err != nil {
		return nil, err
	}
	publication, err := beginPublicationLocked(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	publication.confirm = confirm
	return publication, nil
}

func beginPublicationLocked(ctx context.Context, tx pgx.Tx, id string) (*Publication, error) {
	writes, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	p := &Publication{Tx: writes, lease: tx, run: id}
	if prepare, ok := ctx.Value(publicationCheckKey{}).(func(context.Context, pgx.Tx) (func(context.Context, pgx.Tx) error, error)); ok {
		p.check, err = prepare(ctx, writes)
		if err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *Publication) Commit(ctx context.Context) error {
	var err error
	if p.confirm != nil {
		err = p.confirm(ctx, p.Tx)
	}
	return p.complete(ctx, err)
}

func (p *Publication) Rollback(ctx context.Context) error {
	if p.finished || p.check == nil {
		return p.lease.Rollback(ctx)
	}
	p.finished = true
	p.err = p.discard(ctx, nil, true)
	rollbackErr := p.lease.Rollback(ctx)
	if p.err != nil {
		return p.err
	}
	return rollbackErr
}

// Err exposes a refusal settled during rollback, when a canonical handler cannot return the rollback's error.
func (p *Publication) Err() error { return p.err }

// Abort discards the handler's writes and settles an authoritative refusal.
func (p *Publication) Abort(ctx context.Context, err error) error {
	return p.complete(ctx, err)
}

func (p *Publication) complete(ctx context.Context, err error) error {
	p.finished = true
	p.err = p.finish(ctx, err)
	return p.err
}

func (p *Publication) finish(ctx context.Context, err error) error {
	if err != nil {
		return p.discard(ctx, err, p.check != nil)
	}
	if p.check != nil {
		if err := p.check(ctx, p.Tx); err != nil {
			return p.discard(ctx, err, false)
		}
	}
	if err := p.Tx.Commit(ctx); err != nil {
		return err
	}
	return p.lease.Commit(ctx)
}

func (p *Publication) discard(ctx context.Context, err error, recheck bool) error {
	var refused refusedPublication
	denied := errors.As(err, &refused)
	if !denied && !recheck {
		return err
	}
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
	defer cancel()
	if rollbackErr := p.Tx.Rollback(settle); rollbackErr != nil {
		if !denied {
			return err
		}
		return fmt.Errorf("discard refused publication: %w", rollbackErr)
	}
	if !denied {
		probe, beginErr := p.lease.Begin(settle)
		if beginErr != nil {
			return err
		}
		checked := p.check(settle, probe)
		rollbackErr := probe.Rollback(settle)
		if !errors.As(checked, &refused) {
			return err
		}
		if rollbackErr != nil {
			return fmt.Errorf("discard authority check: %w", rollbackErr)
		}
	}
	if err := commitEnd(settle, p.lease, p.run, refused.end); err != nil {
		return fmt.Errorf("settle refused publication: %w", err)
	}
	return refused.err
}

func commitEnd(ctx context.Context, tx pgx.Tx, id string, end End) error {
	return commitEndChecked(ctx, tx, id, end, nil)
}

func commitEndChecked(ctx context.Context, tx pgx.Tx, id string, end End, confirm func(context.Context, pgx.Tx) error) error {
	record, err := endRun(ctx, tx, id, end)
	if err != nil {
		return err
	}
	if confirm != nil {
		if err := confirm(ctx, tx); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	logRecord(ctx, record)
	return nil
}

// addBudgetUsed is shared by terminal results and drafts that park for review.
// Its arguments follow the run id: calls, working milliseconds, tokens,
// model milliseconds, pace milliseconds and tool milliseconds.
const addBudgetUsed = `budget_used = budget_used || jsonb_build_object(
	'calls', coalesce((budget_used->>'calls')::int, 0) + $2,
	'working_ms', coalesce((budget_used->>'working_ms')::bigint, 0) + $3,
	'tokens', coalesce((budget_used->>'tokens')::int, 0) + $4,
	'model_ms', coalesce((budget_used->>'model_ms')::bigint, 0) + $5,
	'pace_ms', coalesce((budget_used->>'pace_ms')::bigint, 0) + $6,
	'tool_ms', coalesce((budget_used->>'tool_ms')::bigint, 0) + $7)`

// endRun requires the run row lock. The caller logs the returned record only after commit.
func endRun(ctx context.Context, tx pgx.Tx, id string, end End) (modelrun.Record, error) {
	record := modelrun.Record{Aid: "bar-run", Outcome: end.State}
	var firstText *time.Time
	var finished time.Time
	if err := tx.QueryRow(ctx, `
		update going_runs set state = $8, stop_reason = nullif($9, ''), lease_token = null, lease_owner = null,
		  lease_ends_at = null, finished_at = statement_timestamp(), `+addBudgetUsed+`
		where id = $1::uuid
		returning id::text, created_at, first_text_at, finished_at, (budget_used->>'tokens')::int
	`, id, end.Used.Calls, end.Used.WorkingMS, end.Used.Tokens, end.Used.ModelMS, end.Used.PaceMS, end.Used.ToolMS, end.State, end.Reason).
		Scan(&record.Run, &record.Started, &firstText, &finished, &record.OutputTokens); err != nil {
		return modelrun.Record{}, fmt.Errorf("end run %s: %w", id, err)
	}
	if firstText != nil {
		record.FirstText = firstText.Sub(record.Started)
	}
	record.Whole = finished.Sub(record.Started)
	if end.Offers == nil {
		end.Offers = []string{}
	}
	frame, err := json.Marshal(struct {
		State  string   `json:"state"`
		Reason string   `json:"reason,omitempty"`
		Offers []string `json:"offers"`
	}{end.State, end.Reason, end.Offers})
	if err != nil {
		return modelrun.Record{}, err
	}
	if _, err := appendFrames(ctx, tx, id, []Frame{{Name: frameEnd, Data: frame}}); err != nil {
		return modelrun.Record{}, fmt.Errorf("append end frame for %s: %w", id, err)
	}
	if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, RunsChannel, record.Run); err != nil {
		return modelrun.Record{}, fmt.Errorf("announce end of run %s: %w", id, err)
	}
	return record, nil
}

// Recover stops abandoned working runs whose remaining work time has elapsed since lease expiry.
// Expired leases still within that budget remain available for Claim.
func Recover(ctx context.Context, pool *store.Pool) error {
	const reapBatch = 32
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		select r.id::text, coalesce(r.level, 'standard'), `+workingBudgetMS+`
		from going_runs r
		where r.state = 'working' and r.shape <= $1 and `+abandonedUntil+` <= statement_timestamp()
		order by r.lease_ends_at, r.id
		limit $2 for no key update skip locked
	`, Shape, reapBatch)
	if err != nil {
		return fmt.Errorf("read runs past their budget: %w", err)
	}
	type overdue struct {
		id, level string
		budgetMS  int64
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (overdue, error) {
		var r overdue
		err := row.Scan(&r.id, &r.level, &r.budgetMS)
		return r, err
	})
	if err != nil {
		return err
	}
	if len(runs) == 0 {
		return nil
	}
	records := make([]modelrun.Record, 0, len(runs))
	for _, r := range runs {
		reason := fmt.Sprintf("TIME_BUDGET: this run's agent stopped, and no agent took it up within the %s a %s run may work; Continue starts a follow-up with a new budget",
			time.Duration(r.budgetMS)*time.Millisecond, r.level)
		record, err := endRun(ctx, tx, r.id, End{State: "stopped", Reason: reason, Offers: []string{offerContinue}})
		if err != nil {
			return err
		}
		records = append(records, record)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, record := range records {
		logRecord(ctx, record)
	}
	return nil
}

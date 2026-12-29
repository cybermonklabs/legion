package goingrun

import (
	"context"
	"encoding/json"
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
	return commitEnd(ctx, tx, id, End{State: "stopped", Reason: reason})
}

// Finish persists the worker's terminal state and end frame, but only under its live lease.
func Finish(ctx context.Context, pool *store.Pool, id, token string, end End) error {
	if !Ended(end.State) {
		return fmt.Errorf("invalid terminal state %q", end.State)
	}
	for _, offer := range end.Offers {
		if offer != offerContinue {
			return fmt.Errorf("invalid terminal offer %q", offer)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockLease(ctx, tx, id, token); err != nil {
		return err
	}
	return commitEnd(ctx, tx, id, end)
}

func commitEnd(ctx context.Context, tx pgx.Tx, id string, end End) error {
	record, err := endRun(ctx, tx, id, end)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	logRecord(ctx, record)
	return nil
}

// addUsed adds one period's figures to what the run has already spent. Every period of work on
// a run passes through here, whether it ends the run or parks it for its person, so budget_used
// is the whole of what the run has spent. The caller holds the run row lock.
func addUsed(ctx context.Context, tx pgx.Tx, id string, used Used) error {
	_, err := tx.Exec(ctx, `
		update going_runs set budget_used = budget_used || jsonb_build_object(
		    'calls', coalesce((budget_used->>'calls')::int, 0) + $2,
		    'working_ms', coalesce((budget_used->>'working_ms')::bigint, 0) + $3,
		    'tokens', coalesce((budget_used->>'tokens')::int, 0) + $4,
		    'model_ms', coalesce((budget_used->>'model_ms')::bigint, 0) + $5,
		    'pace_ms', coalesce((budget_used->>'pace_ms')::bigint, 0) + $6,
		    'tool_ms', coalesce((budget_used->>'tool_ms')::bigint, 0) + $7)
		where id = $1::uuid
	`, id, used.Calls, used.WorkingMS, used.Tokens, used.ModelMS, used.PaceMS, used.ToolMS)
	if err != nil {
		return fmt.Errorf("save what run %s spent: %w", id, err)
	}
	return nil
}

// endRun requires the run row lock. The caller logs the returned record only after commit.
func endRun(ctx context.Context, tx pgx.Tx, id string, end End) (modelrun.Record, error) {
	record := modelrun.Record{Aid: "bar-run", Outcome: end.State}
	var firstText *time.Time
	var finished time.Time
	if err := addUsed(ctx, tx, id, end.Used); err != nil {
		return modelrun.Record{}, err
	}
	if err := tx.QueryRow(ctx, `
		update going_runs set state = $2, stop_reason = nullif($3, ''), lease_token = null, lease_owner = null,
		  lease_ends_at = null, finished_at = statement_timestamp()
		where id = $1::uuid
		returning id::text, created_at, first_text_at, finished_at, (budget_used->>'tokens')::int
	`, id, end.State, end.Reason).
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

// Recover stops abandoned working runs whose lease ran out more than a period of work ago.
// An expired lease within that period remains available for Claim: its holder may still be at work.
func Recover(ctx context.Context, pool *store.Pool) error {
	const reapBatch = 32
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		select r.id::text
		from going_runs r
		where r.state = 'working' and r.shape <= $1 and `+abandonedUntil+` <= statement_timestamp()
		order by r.lease_ends_at, r.id
		limit $2 for no key update skip locked
	`, Shape, reapBatch)
	if err != nil {
		return fmt.Errorf("read runs no agent took up again: %w", err)
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(runs) == 0 {
		return nil
	}
	reason := fmt.Sprintf("TIME_BUDGET: this run's agent stopped, and no agent took it up within the %s a period of work lasts; Continue starts a follow-up",
		WorkPeriod)
	records := make([]modelrun.Record, 0, len(runs))
	for _, id := range runs {
		record, err := endRun(ctx, tx, id, End{State: "stopped", Reason: reason, Offers: []string{offerContinue}})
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

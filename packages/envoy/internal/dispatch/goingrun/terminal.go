package goingrun

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	offerContinue   = "continue"
	planRejected    = "PLAN_REJECTED"
	agentLostWords  = "AGENT_LOST: this run's agent stopped holding it, and no agent took it up within %s"
	agentLostNext   = "; Continue starts a follow-up"
	timeBudgetWords = "TIME_BUDGET: this run's agent stopped, and no agent took it up within the %s a %s run may work"
	timeBudgetNext  = "; Continue starts a follow-up with a new budget"
	unmadeWords     = `approved change [0-9]+ was not made|approved changes [0-9]+(?:, [0-9]+)* and [0-9]+ were not made`
)

var dispatchReasons = regexp.MustCompile(`^(?:` + strings.Join([]string{
	regexp.QuoteMeta(planRejected), regexp.QuoteMeta(historyTooLarge),
	`(?:` + regexp.QuoteMeta(killedUnended) + `|` + regexp.QuoteMeta(killedAlone) + `)(?:; (?:` + unmadeWords + `))?`,
	`CALL_FAILED: (?:the work on this run stopped three times|` + unmadeWords + `)`,
	strings.Replace(regexp.QuoteMeta(timeBudgetWords), "%s a %s", `[0-9hms.]+ a (?:fast|standard|deep)`, 1) +
		`(?:; (?:` + unmadeWords + `))?` + regexp.QuoteMeta(timeBudgetNext),
	strings.Replace(regexp.QuoteMeta(agentLostWords), "%s", `[0-9hms.]+`, 1) +
		`(?:; (?:` + unmadeWords + `))?` + regexp.QuoteMeta(agentLostNext),
}, "|") + `)$`)

// DispatchReason is true where reason is one that this package writes when it ends a run itself.
func DispatchReason(reason string) bool {
	return dispatchReasons.MatchString(reason)
}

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

// Stop ends the caller's run. An already terminal run stays unchanged, with no second frame or
// record. A missing run, an expired one and one that the caller may not read all return pgx.ErrNoRows.
func Stop(ctx context.Context, pool *store.Pool, id string, caller model.Actor, reason string) error {
	args, err := readBy(id, caller)
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var state string
	if err := tx.QueryRow(ctx, `select r.state from going_runs r where `+visibleRun+` for no key update`, args...).Scan(&state); err != nil {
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
	var stopped bool
	if err := tx.QueryRow(ctx, `select exists (select from going_runs o, going_runs r where r.id = $1::uuid and o.author_login = r.author_login and o.id <> r.id and o.state = 'stopped')`, id).Scan(&stopped); err == nil && stopped && end.State == "done" {
		end.State = "stopped"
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

func usedAdded(at int) string {
	return fmt.Sprintf(`budget_used || jsonb_build_object(
		    'calls', coalesce((budget_used->>'calls')::int, 0) + $%d,
		    'working_ms', coalesce((budget_used->>'working_ms')::bigint, 0) + $%d,
		    'tokens', coalesce((budget_used->>'tokens')::int, 0) + $%d,
		    'model_ms', coalesce((budget_used->>'model_ms')::bigint, 0) + $%d,
		    'pace_ms', coalesce((budget_used->>'pace_ms')::bigint, 0) + $%d,
		    'tool_ms', coalesce((budget_used->>'tool_ms')::bigint, 0) + $%d)`, at, at+1, at+2, at+3, at+4, at+5)
}

// endRun requires the run row lock. The caller logs the returned record only after commit.
func endRun(ctx context.Context, tx pgx.Tx, id string, end End) (modelrun.Record, error) {
	record := modelrun.Record{Aid: "bar-run", Outcome: end.State}
	var firstText *time.Time
	var finished time.Time
	if err := tx.QueryRow(ctx, `
		update going_runs set state = $2, stop_reason = nullif($3, ''), lease_token = null, lease_owner = null,
		  lease_ends_at = null, finished_at = statement_timestamp(),
		  budget_used = `+usedAdded(4)+`
		where id = $1::uuid
		returning id::text, created_at, first_text_at, finished_at, (budget_used->>'tokens')::int
	`, id, end.State, end.Reason, end.Used.Calls, end.Used.WorkingMS, end.Used.Tokens, end.Used.ModelMS, end.Used.PaceMS, end.Used.ToolMS).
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

// Recover stops working runs whose lease ran out more than TakeUpWindow ago and that no agent
// took up again. A lease that ran out within TakeUpWindow remains available for Claim.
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
	lost := fmt.Sprintf(agentLostWords, TakeUpWindow)
	records := make([]modelrun.Record, 0, len(runs))
	for _, id := range runs {
		reason, err := withUnmadeChanges(ctx, tx, id, lost)
		if err != nil {
			return err
		}
		record, err := endRun(ctx, tx, id, End{State: "stopped", Reason: reason + agentLostNext, Offers: []string{offerContinue}})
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

package goingrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	leaseTerm        = 30 * time.Second
	workingPerPerson = 3
	stopsToEnd       = 3
	claimBatch       = 32
	instanceLock     = `select pg_advisory_xact_lock(hashtextextended('going_agent:' || $1, 0))`
	historyFullTurns = 8
	historyByteLimit = 2 << 20
	historyTooLarge  = "HISTORY_TOO_LARGE: the saved history is more than 2 MiB"
	killedUnended    = "AGENT_KILLED: the work on this run stopped three times without an end"
	killedAlone      = "AGENT_KILLED: the command-bar worker died three times while working on this run alone"

	// Claim and Recover use the same deadline: the expired lease plus the work time the run had left.
	workingBudgetMS = `(case r.level when 'fast' then 90000 when 'deep' then 1200000 else 300000 end)`
	modelCallLimit  = `(case r.level when 'fast' then 6 when 'deep' then 80 else 24 end)`
	notHeld         = `(r.lease_ends_at is null or r.lease_ends_at <= statement_timestamp())`
	abandonedUntil  = `r.lease_ends_at + make_interval(secs =>
		greatest(` + workingBudgetMS + ` - coalesce((r.budget_used->>'working_ms')::bigint, 0), 0) / 1000.0)`
)

func lockInstanceRuns(ctx context.Context, tx pgx.Tx, instance string) error {
	return store.ExecLockWait(ctx, tx, instanceLock, instance)
}

var (
	ErrDecisionCallBudget = errors.New("the run has spent its model calls")
	ErrDecisionTimeBudget = errors.New("the run has spent its working time")
)

// Claimed holds the run and the lease that permits its worker to write.
type Claimed struct {
	Run
	Login, Kind string
	Shape       int
	CallLimit   int
	LeaseToken  string
	LeaseEndsAt time.Time
	History     []SavedStep
}

type SavedStep struct {
	Number int
	Kind   string
	Note   string
	Body   json.RawMessage
	// Source is the call descriptor for a tool step, even after its body is compacted.
	Source json.RawMessage
}

// Claim takes the oldest ready run it can lock, or returns nil. A positive limit bounds the
// instance's live leases. Every takeover gives the run a new token, even for the same instance.
// A lease that ran out counts against its run as a crash does, and the third ends the run instead.
// So a server that dies counts against each run it held, unlike ReleaseInstance, which counts a
// crash only against a run its process held alone. A run that HoldClaim set aside waits out its hold,
// and Claim then takes it after every other ready run.
func Claim(ctx context.Context, pool *store.Pool, instance string, limit int64) (*Claimed, error) {
	return claim(ctx, pool, instance, limit, savedHistory)
}

func claim(ctx context.Context, pool *store.Pool, instance string, limit int64,
	read func(context.Context, pgx.Tx, string) ([]SavedStep, bool, error)) (*Claimed, error) {
	if instance == "" {
		return nil, errors.New("a claim must name its instance")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if limit > 0 {
		if err := lockInstanceRuns(ctx, tx, instance); err != nil {
			return nil, fmt.Errorf("lock the instance's runs: %w", err)
		}
		var held int64
		if err := tx.QueryRow(ctx, `
			select count(*) from going_runs where state = 'working' and lease_owner = $1 and lease_ends_at > statement_timestamp()
		`, instance).Scan(&held); err != nil {
			return nil, fmt.Errorf("count the instance's working runs: %w", err)
		}
		if held >= limit {
			return nil, nil
		}
	}

	rows, err := tx.Query(ctx, `
		select r.id::text, r.author_login from going_runs r
		where r.state in ('queued', 'working') and r.shape <= $1
		  and ((r.state = 'queued' and `+notHeld+`) or (r.lease_ends_at <= statement_timestamp() and `+abandonedUntil+` > statement_timestamp()))
		order by r.state = 'queued' and r.lease_ends_at is not null, r.created_at, r.id
		limit $2 for no key update skip locked
	`, Shape, claimBatch)
	if err != nil {
		return nil, fmt.Errorf("read ready runs: %w", err)
	}
	type candidate struct{ id, login string }
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.id, &c.login)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("read ready runs: %w", err)
	}
	unavailable := make(map[string]bool)
	for _, c := range candidates {
		if unavailable[c.login] {
			continue
		}
		// The sweep takes the person before the run rows. Don't wait with rows already held.
		var locked bool
		if err := tx.QueryRow(ctx, tryPersonLock, c.login).Scan(&locked); err != nil {
			return nil, fmt.Errorf("lock the person's runs: %w", err)
		}
		if !locked {
			unavailable[c.login] = true
			continue
		}
		var working int
		if err := tx.QueryRow(ctx, `
			select count(*) from going_runs where author_login = $1 and state = 'working' and lease_ends_at > statement_timestamp()
		`, c.login).Scan(&working); err != nil {
			return nil, fmt.Errorf("count the person's working runs: %w", err)
		}
		if working >= workingPerPerson {
			unavailable[c.login] = true
			continue
		}
		claimed := Claimed{Login: c.login}
		var kills int
		claimed.Run, err = scanRun(tx.QueryRow(ctx, `
			update going_runs r set state = 'working', kills = kills + (state = 'working')::int, lease_token = gen_random_uuid(), lease_owner = $2,
			  lease_ends_at = statement_timestamp() + make_interval(secs => $3),
			  budget_used = case when budget_used ? 'queued_ms' then budget_used
			    else budget_used || jsonb_build_object('queued_ms',
			      greatest(floor(extract(epoch from statement_timestamp() - created_at) * 1000), 0)::bigint) end
			where id = $1::uuid and (state = 'queued' or `+abandonedUntil+` > statement_timestamp())
			returning `+runColumns+`, coalesce(r.kind, ''), r.shape, r.lease_token::text, r.lease_ends_at, `+modelCallLimit+`, r.kills
		`, c.id, instance, leaseTerm.Seconds()), &claimed.Kind, &claimed.Shape, &claimed.LeaseToken, &claimed.LeaseEndsAt, &claimed.CallLimit, &kills)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // The work budget ran out since the candidate read.
		}
		if err != nil {
			return nil, fmt.Errorf("lease run %s: %w", c.id, err)
		}
		if kills >= stopsToEnd {
			reason, err := withUnmadeChanges(ctx, tx, c.id, killedUnended)
			if err != nil {
				return nil, err
			}
			return nil, commitEnd(ctx, tx, c.id, End{State: "failed", Reason: reason})
		}
		if err := ensureGoingRunInteraction(ctx, tx, c.id); err != nil {
			return nil, err
		}
		history, tooLarge, err := read(ctx, tx, c.id)
		if err != nil {
			return nil, err
		}
		if tooLarge {
			return nil, commitEnd(ctx, tx, c.id, End{State: "failed", Reason: historyTooLarge})
		}
		claimed.History = history
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return &claimed, nil
	}
	return nil, nil
}

// Older steps retain their notes, not the bodies or complete tool responses.
func savedHistory(ctx context.Context, tx pgx.Tx, id string) ([]SavedStep, bool, error) {
	rows, err := tx.Query(ctx, `
		with tail as (
			select step from going_run_steps where run_id = $1::uuid and step > 0 and kind = 'model'
			order by step desc offset $2 limit 1
		), history as (
			select step, kind, note, case when step >= coalesce((select step from tail), 0) then body end as body,
			  case when kind = 'tool' then body->'call' end as source
			from going_run_steps where run_id = $1::uuid and step > 0
			union all
			select distinct l.step, 'plan-row', 'Processed an approved change', null::jsonb, null::jsonb
			from going_plan_landings l where l.run_id = $1::uuid
			and not exists (select from going_run_steps s where s.run_id = l.run_id and s.step = l.step)
		), sized as (
			select coalesce(sum(octet_length(note) + coalesce(octet_length(body::text), 0) +
			  coalesce(octet_length(source::text), 0)), 0) > $3 as too_large
			from history
		)
		select s.too_large, h.step, h.kind, h.note, h.body, h.source
		from sized s left join history h on not s.too_large order by h.step
	`, id, historyFullTurns-1, historyByteLimit)
	if err != nil {
		return nil, false, fmt.Errorf("read saved history: %w", err)
	}
	defer rows.Close()
	var history []SavedStep
	for rows.Next() {
		var tooLarge bool
		var number *int
		var kind, note *string
		var body, source []byte
		if err := rows.Scan(&tooLarge, &number, &kind, &note, &body, &source); err != nil {
			return nil, false, err
		}
		if tooLarge {
			return nil, true, nil
		}
		if number != nil {
			history = append(history, SavedStep{Number: *number, Kind: *kind, Note: *note, Body: body, Source: source})
		}
	}
	return history, false, rows.Err()
}

// ClaimSteps claims as Claim does, for a worker that goes on from the number of its last step and
// reads nothing that the steps hold: the History it gives has each step's number and kind alone, so
// the size of the saved bodies ends no run.
func ClaimSteps(ctx context.Context, pool *store.Pool, instance string, limit int64) (*Claimed, error) {
	return claim(ctx, pool, instance, limit, savedSteps)
}

func savedSteps(ctx context.Context, tx pgx.Tx, id string) ([]SavedStep, bool, error) {
	rows, err := tx.Query(ctx, `
		select step, kind from going_run_steps where run_id = $1::uuid and step > 0
		union all
		select distinct l.step, 'plan-row' from going_plan_landings l where l.run_id = $1::uuid
		and not exists (select from going_run_steps s where s.run_id = l.run_id and s.step = l.step)
		order by step
	`, id)
	if err != nil {
		return nil, false, fmt.Errorf("read the saved steps: %w", err)
	}
	steps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SavedStep, error) {
		var step SavedStep
		err := row.Scan(&step.Number, &step.Kind)
		return step, err
	})
	return steps, false, err
}

// Renew extends a still-live lease belonging to instance. Expiry cannot be undone by renewal.
func Renew(ctx context.Context, pool *store.Pool, id, instance, token string) (time.Time, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockInstanceRuns(ctx, tx, instance); err != nil {
		return time.Time{}, err
	}
	var login string
	if err := tx.QueryRow(ctx, `select author_login from going_runs where id = $1::uuid`, id).Scan(&login); err != nil {
		return time.Time{}, err
	}
	// Serialize renewals with both claimant counts: at the old deadline neither count should
	// miss a renewal that has extended the lease but not yet committed.
	if err := lockPersonRuns(ctx, tx, login); err != nil {
		return time.Time{}, err
	}
	if err := lockLease(ctx, tx, id, token); err != nil {
		return time.Time{}, err
	}
	var until time.Time
	if err := tx.QueryRow(ctx, `
		update going_runs set lease_ends_at = statement_timestamp() + make_interval(secs => $3)
		where id = $1::uuid and lease_owner = $2 and lease_ends_at > statement_timestamp()
		returning lease_ends_at
	`, id, instance, leaseTerm.Seconds()).Scan(&until); err != nil {
		return time.Time{}, err
	}
	return until, tx.Commit(ctx)
}

// Acquire the row before checking the deadline so lock waits do not let an expired worker write.
func lockLease(ctx context.Context, tx pgx.Tx, id, token string) error {
	var held int
	return tx.QueryRow(ctx, `
		with lease as materialized (
			select lease_ends_at from going_runs
			where id = $1::uuid and lease_token = $2::uuid and state = 'working'
			for no key update
		)
		select 1 from lease where lease_ends_at > clock_timestamp()
	`, id, token).Scan(&held)
}

// WithLeasedPlan saves a proposal and publishes its event in the same transaction.
// keep runs under the lease lock and returns the inserted plan number, or zero on replay.
// confirm rechecks the caller's grant after any blocking append and before commit.
// The run's first plan logs a bar-plan record after the commit: the time from the run's start to
// the frame that shows the plan.
func WithLeasedPlan(ctx context.Context, pool *store.Pool, id, token string, keep func(pgx.Tx) (int, error), confirm func(pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockLease(ctx, tx, id, token); err != nil {
		return err
	}
	plan, err := keep(tx)
	if err != nil {
		return err
	}
	if err := lockLease(ctx, tx, id, token); err != nil {
		return err
	}
	var record *modelrun.Record
	if plan != 0 {
		var data []byte
		if err := tx.QueryRow(ctx, `
			select jsonb_build_object('plan', plan, 'state', state) from going_plans
			where run_id = $1::uuid and plan = $2`, id, plan).Scan(&data); err != nil {
			return err
		}
		sequence, err := appendFrames(ctx, tx, id, []Frame{{Name: framePlan, Data: data}})
		if err != nil {
			return err
		}
		if plan == 1 {
			if record, err = firstPlanRecord(ctx, tx, id, sequence); err != nil {
				return err
			}
		}
	}
	if err := lockLease(ctx, tx, id, token); err != nil {
		return err
	}
	if err := confirm(tx); err != nil {
		return err
	}
	if err := lockLease(ctx, tx, id, token); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if record != nil {
		logRecord(ctx, *record)
	}
	return nil
}

func firstPlanRecord(ctx context.Context, tx pgx.Tx, id string, sequence int64) (*modelrun.Record, error) {
	record := modelrun.Record{Aid: "bar-plan", Run: id, Outcome: "waiting"}
	var planned time.Time
	if err := tx.QueryRow(ctx, `
		select r.created_at, e.created_at from going_runs r
		join going_run_events e on e.run_id = r.id and e.sequence = $2
		where r.id = $1::uuid`, id, sequence).Scan(&record.Started, &planned); err != nil {
		return nil, err
	}
	record.FirstText = planned.Sub(record.Started)
	record.Whole = record.FirstText
	return &record, nil
}

// NewStep is a worker's persisted model or tool step and the frames it produced. Whole, when
// supplied, is the original tool result as text rather than a JSONB re-encoding of those bytes.
type NewStep struct {
	Number int
	Kind   string
	Body   json.RawMessage
	Note   string
	Whole  *string
	Frames []Frame
	// PrepareFrames can edit frames under the same lease and transaction as the step.
	PrepareFrames func(context.Context, pgx.Tx, []Frame) error
}

// Step persists the step and its frames atomically. A retry of a saved step returns the latest
// sequence without adding frames. A caller without a live lease gets pgx.ErrNoRows.
func Step(ctx context.Context, pool *store.Pool, id, token string, step NewStep) (int64, error) {
	if step.Number < 1 || step.Kind == "" || !json.Valid(step.Body) {
		return 0, errors.New("a step must have a positive number, a kind and a JSON body")
	}
	if err := validateWorkerFrames(step.Frames); err != nil {
		return 0, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockLease(ctx, tx, id, token); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `
		with saved as (
			insert into going_run_steps (run_id, step, kind, body, note, whole, created_at)
			values ($1::uuid, $2, $3, $4::jsonb, $5, $6::text, statement_timestamp())
			on conflict (run_id, step) do nothing
			returning created_at
		), stamped as (
			update going_runs r set first_step_at = saved.created_at from saved
			where r.id = $1::uuid and r.first_step_at is null
		)
		select created_at from saved
	`, id, step.Number, step.Kind, []byte(step.Body), step.Note, step.Whole)
	if err != nil {
		return 0, err
	}
	frames := step.Frames
	if tag.RowsAffected() == 0 {
		frames = nil
	} else if step.PrepareFrames != nil && len(frames) != 0 {
		if err := step.PrepareFrames(ctx, tx, frames); err != nil {
			return 0, err
		}
	}
	sequence, err := appendFrames(ctx, tx, id, frames)
	if err != nil {
		return 0, err
	}
	return sequence, tx.Commit(ctx)
}

// ReadRecordStep is the number of the step that holds what the server read for a worker. No worker
// numbers it, and no history gives it.
const ReadRecordStep = 0

// KeepReadRecord writes what the server read for a worker into the run's ReadRecordStep, under the
// worker's lease. keep gets the body stored there, nil when there is none, and gives the body to store.
func KeepReadRecord(ctx context.Context, pool *store.Pool, id, token, kind, note string, keep func(stored []byte) ([]byte, error)) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockLease(ctx, tx, id, token); err != nil {
		return err
	}
	var stored []byte
	err = tx.QueryRow(ctx, `select body from going_run_steps where run_id = $1::uuid and step = $2`, id, ReadRecordStep).Scan(&stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	body, err := keep(stored)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into going_run_steps (run_id, step, kind, body, note) values ($1::uuid, $2, $3, $4::jsonb, $5)
		on conflict (run_id, step) do update set body = excluded.body`, id, ReadRecordStep, kind, []byte(body), note); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Append saves frames without a step, for example the start of a tool call. It uses the same
// lease check and sequence as Step.
func Append(ctx context.Context, pool *store.Pool, id, token string, frames []Frame) (int64, error) {
	if err := validateWorkerFrames(frames); err != nil {
		return 0, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockLease(ctx, tx, id, token); err != nil {
		return 0, err
	}
	sequence, err := appendFrames(ctx, tx, id, frames)
	if err != nil {
		return 0, err
	}
	return sequence, tx.Commit(ctx)
}

// ActiveLease is the authority and work window attached to a live lease.
type ActiveLease struct {
	Login      string
	BudgetEnds time.Time
}

// ReadLease verifies a lease without holding a database lock during an external call.
// The caller must check again before it consumes the answer.
func ReadLease(ctx context.Context, q store.Queryer, id, token string) (ActiveLease, error) {
	var lease ActiveLease
	err := q.QueryRow(ctx, `
		select author_login, statement_timestamp() + make_interval(secs =>
		  greatest(`+workingBudgetMS+` - coalesce((r.budget_used->>'working_ms')::bigint, 0), 0) / 1000.0)
		from going_runs r where id = $1::uuid and lease_token = $2::uuid
		  and state = 'working' and lease_ends_at > clock_timestamp()
	`, id, token).Scan(&lease.Login, &lease.BudgetEnds)
	return lease, err
}

// ReserveDecision charges one batch to a live run before Dispatch contacts the provider.
// The lease's row lock serializes competing batches and Stop.
func ReserveDecision(ctx context.Context, pool *store.Pool, id, token string) (int, time.Duration, error) {
	var spent *int
	var workLeft int64
	err := pool.QueryRow(ctx, `
		with held as materialized (
			select id, lease_ends_at, `+modelCallLimit+` as call_limit,
			  coalesce((r.budget_used->>'calls')::int, 0) as calls,
			  `+workingBudgetMS+` - coalesce((r.budget_used->>'working_ms')::bigint, 0) as work_left
			from going_runs r where id = $1::uuid and lease_token = $2::uuid and state = 'working'
			for no key update
		), live as materialized (
			select * from held where lease_ends_at > clock_timestamp()
		), charged as (
			update going_runs r set budget_used = jsonb_set(r.budget_used, '{calls}', to_jsonb(live.calls + 1))
			from live where r.id = live.id and live.calls < live.call_limit and live.work_left > 0
			returning live.calls + 1 as spent
		)
		select spent, work_left from live left join charged on true
	`, id, token).Scan(&spent, &workLeft)
	switch {
	case err != nil:
		return 0, 0, err
	case workLeft <= 0:
		return 0, 0, ErrDecisionTimeBudget
	case spent == nil:
		return 0, 0, ErrDecisionCallBudget
	default:
		return *spent, time.Duration(workLeft) * time.Millisecond, nil
	}
}

// ReleaseClaim returns an unhanded run to the queue only under the exact live lease Claim made.
// It leaves the saved steps, budget and crash count alone.
func ReleaseClaim(ctx context.Context, pool *store.Pool, id, token string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockLease(ctx, tx, id, token); err != nil {
		return err
	}
	if err := requeueRuns(ctx, tx, []string{id}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// HoldClaim returns an unhanded run to the queue only under the exact live lease Claim made, and
// keeps every claim from taking it until hold passes. It leaves the saved steps, budget and crash
// count alone.
func HoldClaim(ctx context.Context, pool *store.Pool, id, token string, hold time.Duration) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockLease(ctx, tx, id, token); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update going_runs set state = 'queued', lease_owner = null, lease_token = null,
		lease_ends_at = statement_timestamp() + make_interval(secs => $2) where id = $1::uuid`, id, hold.Seconds()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReleaseUnfinished returns a run to the queue whose approved rows the server could not write now.
// Each return counts against the run as a crash does, and the third ends the run instead.
func ReleaseUnfinished(ctx context.Context, pool *store.Pool, id, token string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockLease(ctx, tx, id, token); err != nil {
		return err
	}
	var kills int
	if err := tx.QueryRow(ctx, `update going_runs set kills = kills + 1 where id = $1::uuid returning kills`, id).Scan(&kills); err != nil {
		return err
	}
	if kills >= stopsToEnd {
		unmade, err := unmadeRows(ctx, tx, id)
		if err != nil {
			return err
		}
		return commitEnd(ctx, tx, id, End{State: "failed", Reason: "CALL_FAILED: " + unmadeChanges(unmade)})
	}
	if err := requeueRuns(ctx, tx, []string{id}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func unmadeRows(ctx context.Context, tx pgx.Tx, id string) ([]int, error) {
	rows, err := tx.Query(ctx, `select r.row from going_plan_rows r
		where r.run_id = $1::uuid and r.state = 'approved'
		  and r.plan = (select max(p.plan) from going_plans p where p.run_id = $1::uuid)
		order by r.row`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

func withUnmadeChanges(ctx context.Context, tx pgx.Tx, id, reason string) (string, error) {
	unmade, err := unmadeRows(ctx, tx, id)
	if err != nil || len(unmade) == 0 {
		return reason, err
	}
	return reason + "; " + unmadeChanges(unmade), nil
}

func unmadeChanges(rows []int) string {
	names := make([]string, len(rows))
	for i, row := range rows {
		names[i] = strconv.Itoa(row + 1)
	}
	switch len(names) {
	case 0:
		return "the work on this run stopped three times"
	case 1:
		return "approved change " + names[0] + " was not made"
	}
	return "approved changes " + strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + " were not made"
}

// ReleaseUnfinishedEnds reports whether ReleaseUnfinished would end the run instead of returning it
// to the queue. It reads no lease: the final try and ReleaseUnfinished each hold the lease, so a
// worker that lost it changes nothing either way.
func ReleaseUnfinishedEnds(ctx context.Context, q store.Queryer, id string) (bool, error) {
	var ends bool
	err := q.QueryRow(ctx, `select kills + 1 >= $2 from going_runs where id = $1::uuid`, id, stopsToEnd).Scan(&ends)
	return ends, err
}

// ReleaseInstance releases only this instance's leases. A crash while working on
// one run counts against that run. On its third such crash the run ends instead.
func ReleaseInstance(ctx context.Context, pool *store.Pool, instance string, crashed bool) (int, bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `select id::text from going_runs
		where lease_owner = $1 and state = 'working' order by id for no key update`, instance)
	if err != nil {
		return 0, false, err
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(runs) == 0 {
		return 0, false, err
	}
	alone := len(runs) == 1
	if alone && crashed {
		var kills int
		if err := tx.QueryRow(ctx, `update going_runs set kills = kills + 1 where id = $1::uuid returning kills`, runs[0]).Scan(&kills); err != nil {
			return 0, alone, err
		}
		if kills >= stopsToEnd {
			reason, err := withUnmadeChanges(ctx, tx, runs[0], killedAlone)
			if err != nil {
				return 0, alone, err
			}
			return 1, alone, commitEnd(ctx, tx, runs[0], End{State: "failed", Reason: reason})
		}
	}
	if err := requeueRuns(ctx, tx, runs); err != nil {
		return 0, alone, err
	}
	return len(runs), alone, tx.Commit(ctx)
}

func requeueRuns(ctx context.Context, tx pgx.Tx, runs []string) error {
	_, err := tx.Exec(ctx, `with released as (
		update going_runs set state = 'queued', lease_owner = null,
		  lease_ends_at = null, lease_token = null where id = any($1::uuid[]) returning id
	) select pg_notify($2, id::text) from released`, runs, RunsChannel)
	return err
}

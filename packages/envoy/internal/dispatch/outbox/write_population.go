package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	writePopulationBatchLimit = 128
	writePopulationDays       = 35
	writePopulationRetry      = 2 * time.Minute
	writePopulationBackoff    = 15 * time.Minute
	writePopulationDrainBound = 5 * time.Second
	writePopulationSendBound  = 2 * time.Second
	writePopulationScope      = "coverage"
)

// WritePopulationFilter is the subject pattern the event store's copier must cover.
func WritePopulationFilter() string {
	return contracts.DispatchRecordSubject("*", writePopulationScope, events.WritePopulationVerified)
}

func (o *Outbox) startWritePopulationWork(ctx context.Context, hold *duty.Hold) func() {
	if o.deps.CoverageStore == nil || o.deps.Publisher == nil {
		return func() {}
	}
	worker, stop := context.WithCancel(poolguard.ForConcurrentWorker(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		duty.RunWoken(worker, duty.WokenLoop{Pass: func(ctx context.Context) time.Time {
			if !o.deps.Publisher.Connected() || o.pastDeadline(hold) {
				return time.Now().Add(writePopulationRetry)
			}
			pass, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			var now time.Time
			if err := o.deps.CoverageStore.QueryRow(pass, `select clock_timestamp()`).Scan(&now); err != nil {
				if ctx.Err() == nil {
					o.deps.log().Warn("dispatch coverage: cannot read PostgreSQL time", "error", err)
				}
				return time.Now().Add(writePopulationRetry)
			}
			to := now.UTC().Truncate(24 * time.Hour)
			again, err := o.writePopulationPass(pass, hold, to)
			if err != nil && ctx.Err() == nil {
				o.deps.log().Warn("dispatch coverage: receipt not recorded or sent", "covered_to", to, "error", err)
			}
			if again || err != nil {
				return time.Now().Add(writePopulationRetry)
			}
			return time.Now().Add(to.AddDate(0, 0, 1).Add(time.Second).Sub(now))
		}})
	}()
	return func() { stop(); <-done }
}

func (o *Outbox) writePopulationPass(ctx context.Context, hold fence, to time.Time) (bool, error) {
	deps := o.deps
	if deps.CoverageStore == nil || deps.Publisher == nil || !deps.Publisher.Connected() || o.pastDeadline(hold) {
		return false, nil
	}
	if deps.CoverageReady != nil {
		if err := deps.CoverageReady(ctx); err != nil {
			return false, err
		}
	}
	drain, stop := context.WithTimeout(ctx, writePopulationDrainBound)
	legacy, legacyErr := settleLegacyWritePopulations(drain, deps)
	sent, queued, deliveryErr := o.sendWritePopulations(drain, hold, writePopulationBatchLimit)
	stop()

	expired, err := deps.CoverageStore.Exec(ctx, `with expired as (
		select covered_to, project_key from dispatch_write_population_attempts
		where covered_to <= date_trunc('day', statement_timestamp(), 'UTC') - $1 * interval '24 hours'
		order by covered_to, project_key limit $2
	)
	delete from dispatch_write_population_attempts a using expired e
	where (a.covered_to, a.project_key) = (e.covered_to, e.project_key)`, writePopulationDays, writePopulationBatchLimit)
	passErr := errors.Join(legacyErr, deliveryErr, err)
	windows, err := writePopulationWindows(ctx, deps, to)
	if err != nil {
		return true, errors.Join(passErr, err)
	}
	again := legacy || queued || expired.RowsAffected() == writePopulationBatchLimit || len(windows) == writePopulationBatchLimit
	horizon := events.NewHorizon(deps.CoverageStore)
	for _, window := range windows {
		if !window.due {
			again = true
			break
		}
		if ctx.Err() != nil || !deps.Publisher.Connected() || o.pastDeadline(hold) {
			return true, errors.Join(passErr, ctx.Err())
		}
		claimed, err := deps.CoverageStore.Exec(ctx, `insert into dispatch_write_population_attempts as a
			(covered_to, project_key, retry_at)
			values ($1, $2, statement_timestamp() + make_interval(secs => $3))
			on conflict (covered_to, project_key) do update set retry_at = excluded.retry_at
			where a.retry_at <= statement_timestamp()`, window.to, window.project, writePopulationBackoff.Seconds())
		if err != nil {
			return true, errors.Join(passErr, err)
		}
		if claimed.RowsAffected() == 0 {
			again = true
			continue
		}
		observed, err := events.ObserveDispatchWritePopulation(ctx, deps.CoverageStore, horizon, window.project, window.to)
		if err == nil {
			if !deps.Publisher.Connected() || o.pastDeadline(hold) {
				return true, passErr
			}
			_, err = stageWritePopulation(ctx, deps, window.project, observed)
		}
		if err != nil {
			again = true
			passErr = errors.Join(passErr, err)
		}
	}
	if sent == writePopulationBatchLimit {
		return true, passErr
	}
	_, queued, sendErr := o.sendWritePopulations(ctx, hold, writePopulationBatchLimit-sent)
	return again || queued, errors.Join(passErr, sendErr)
}

type writePopulationWindow struct {
	to      time.Time
	project string
	due     bool
}

func writePopulationWindows(ctx context.Context, deps Deps, to time.Time) ([]writePopulationWindow, error) {
	rows, err := deps.CoverageStore.Query(ctx, `with days as (
		select $1::timestamptz - n * interval '24 hours' as covered_to
		from generate_series(0, $2::integer - 1) n
	), oldest as (
		select created_at from events order by created_at, id limit 1
	)
	select d.covered_to, p.key, a.retry_at is null or a.retry_at <= statement_timestamp()
	from days d cross join oldest o cross join projects p
	left join dispatch_write_population_attempts a on (a.covered_to, a.project_key) = (d.covered_to, p.key)
	left join dispatch_write_population_receipts r
		on (r.covered_to, r.project_key) = (d.covered_to, p.key) and r.source_anchor is not null
	left join events e on e.id = r.event_id
	where p.visibility = 'public' and d.covered_to <= date_trunc('day', statement_timestamp(), 'UTC')
		and d.covered_to > statement_timestamp() - $2 * interval '24 hours'
		and o.created_at <= d.covered_to - interval '24 hours'
		and r.send_after is null and e.published_at is null
	order by a.retry_at nulls first, d.covered_to, p.key
	limit $3`, to, writePopulationDays, writePopulationBatchLimit)
	if err != nil {
		return nil, fmt.Errorf("list the observable project days for coverage: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (writePopulationWindow, error) {
		var window writePopulationWindow
		err := row.Scan(&window.to, &window.project, &window.due)
		return window, err
	})
}

const writePopulationLegacyRefusal = "coverage receipt schema predates source anchors"

func settleLegacyWritePopulations(ctx context.Context, deps Deps) (bool, error) {
	settled, err := deps.CoverageStore.Exec(ctx, `with pending as (
		select event_id from dispatch_write_population_receipts where not settled and source_anchor is null
		order by event_id limit $1 for update
	), dropped as (
		update events e set publish_error = $2 from pending p
		where e.id = p.event_id and e.published_at is null
	)
	update dispatch_write_population_receipts r set settled = true from pending p where r.event_id = p.event_id`,
		writePopulationBatchLimit, writePopulationLegacyRefusal)
	return settled.RowsAffected() == writePopulationBatchLimit, err
}

func stageWritePopulation(ctx context.Context, deps Deps, project string, observed events.DispatchWritePopulation) (int64, error) {
	if observed.SchemaVersion != events.WritePopulationSchemaVersion {
		return 0, fmt.Errorf("cannot stage coverage receipt schema %d", observed.SchemaVersion)
	}
	tx, err := deps.CoverageStore.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var public bool
	err = tx.QueryRow(ctx, `select visibility = 'public' from projects where key = $1 for no key update`, project).Scan(&public)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !public {
		return 0, events.ErrWritePopulationScope
	}
	if err != nil {
		return 0, err
	}
	var previous int64
	var current, legacyPending bool
	err = tx.QueryRow(ctx, `select r.event_id,
		r.source_anchor is not null and (r.send_after is not null or e.published_at is not null),
		not r.settled and r.source_anchor is null and e.published_at is null
		from dispatch_write_population_receipts r join events e on e.id = r.event_id
		where (r.covered_to, r.project_key) = ($1, $2) for update of r`, observed.CoveredTo, project).
		Scan(&previous, &current, &legacyPending)
	if err == nil && current {
		return previous, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	stable, err := events.VerifyDispatchWritePopulationAnchor(ctx, tx, observed.Anchor)
	if err != nil {
		return 0, err
	}
	if !stable {
		return 0, events.ErrWritePopulationPending
	}
	if legacyPending {
		if _, err := tx.Exec(ctx, `update events set publish_error = $2 where id = $1`, previous, writePopulationLegacyRefusal); err != nil {
			return 0, err
		}
	}
	written, err := deps.Broker.Append(ctx, tx, model.Event{
		Type: events.WritePopulationVerified, Actor: model.Actor{Kind: "system", ID: "dispatch"},
		Payload: events.DispatchWritePopulationRecord{Pending: true},
	})
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `insert into dispatch_write_population_receipts
			(event_id, project_key, covered_to, body, settled, source_anchor, send_after)
		values ($1, $2, $3, $4, true, $5, statement_timestamp())
		on conflict (covered_to, project_key) do update set event_id = excluded.event_id,
			body = excluded.body, settled = true, source_anchor = excluded.source_anchor, send_after = excluded.send_after`,
		written.ID, project, observed.CoveredTo, observed, observed.Anchor)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `delete from dispatch_write_population_attempts where covered_to = $1 and project_key = $2`,
		observed.CoveredTo, project); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return written.ID, nil
}

type writePopulationWork struct {
	id      int64
	project string
	due     bool
}

func (o *Outbox) sendWritePopulations(ctx context.Context, hold fence, limit int) (int, bool, error) {
	rows, err := o.deps.CoverageStore.Query(ctx, `select event_id, project_key, send_after <= statement_timestamp()
		from dispatch_write_population_receipts where send_after is not null order by send_after, event_id limit $1`, limit)
	if err != nil {
		return 0, true, err
	}
	work, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (writePopulationWork, error) {
		var item writePopulationWork
		err := row.Scan(&item.id, &item.project, &item.due)
		return item, err
	})
	if err != nil {
		return 0, true, err
	}
	var sendErr error
	dropped := false
	for i, item := range work {
		if !item.due || !o.deps.Publisher.Connected() || o.pastDeadline(hold) {
			return i, true, sendErr
		}
		if ctx.Err() != nil {
			return i, true, errors.Join(sendErr, ctx.Err())
		}
		claimed, err := o.deps.CoverageStore.Exec(ctx, `update dispatch_write_population_receipts
			set send_after = statement_timestamp() + make_interval(secs => $2)
			where event_id = $1 and send_after <= statement_timestamp()`, item.id, writePopulationBackoff.Seconds())
		if err != nil {
			return i, true, errors.Join(sendErr, err)
		}
		if claimed.RowsAffected() == 0 {
			continue
		}
		refused, err := o.sendWritePopulation(ctx, hold, item)
		dropped = dropped || refused
		if err != nil {
			sendErr = errors.Join(sendErr, fmt.Errorf("send coverage receipt %d: %w", item.id, err))
		}
	}
	return len(work), len(work) == limit || dropped || sendErr != nil, sendErr
}

func (o *Outbox) sendWritePopulation(ctx context.Context, hold fence, work writePopulationWork) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, writePopulationSendBound)
	defer cancel()
	tx, err := o.deps.CoverageStore.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var visibility bool
	err = tx.QueryRow(ctx, `select visibility = 'public' from projects where key = $1 for share`, work.project).Scan(&visibility)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	var event model.Event
	var payload events.DispatchWritePopulation
	var issued time.Time
	var anchor *events.DispatchWritePopulationAnchor
	err = tx.QueryRow(ctx, `select e.created_at, r.body, r.source_anchor, clock_timestamp()
		from dispatch_write_population_receipts r join events e on e.id = r.event_id
		where r.event_id = $1 and r.send_after is not null and r.project_key = $2
		  and e.type = $3 and e.issue_key is null and e.artifact_id is null and e.project_key is null
		for update of r`, work.id, work.project, events.WritePopulationVerified).Scan(&event.CreatedAt, &payload, &anchor, &issued)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	decision := ""
	switch {
	case !visibility:
		decision = "project is not public"
	case !issued.Before(payload.ExpiresAt):
		decision = "coverage receipt expired before publication"
	case payload.SchemaVersion != events.WritePopulationSchemaVersion || anchor == nil:
		decision = writePopulationLegacyRefusal
	default:
		stable, err := events.VerifyDispatchWritePopulationAnchor(ctx, tx, *anchor)
		if err != nil {
			return false, err
		}
		if !stable {
			decision = "coverage receipt source anchor no longer matches"
		}
	}
	if decision != "" {
		if _, err := tx.Exec(ctx, `update events set publish_error = $2 where id = $1`, work.id, decision); err != nil {
			return false, err
		}
	} else {
		event.ID, event.Project, event.Type, event.Payload = work.id, work.project, events.WritePopulationVerified, payload
		event.Actor = model.Actor{Kind: "system", ID: "dispatch"}
		item, err := writePopulationEnvelope(event)
		if err != nil {
			return false, err
		}
		stopAt, _ := ctx.Deadline()
		window := o.deps.Publisher.WindowUntil(func() time.Time {
			deadline := hold.Deadline()
			if deadline.Before(stopAt) {
				return deadline
			}
			return stopAt
		})
		if err := ctx.Err(); err != nil {
			return false, err
		}
		answer := window.PublishAsync(item)
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case err := <-answer:
			if err != nil {
				return false, err
			}
		}
		if _, err := tx.Exec(ctx, `update events set published_at = clock_timestamp(), published_destinations = array[$2::text] where id = $1`, work.id, item.Topic); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(ctx, `update dispatch_write_population_receipts set send_after = null where event_id = $1`, work.id); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	if decision != "" {
		o.deps.log().Warn("dispatch coverage: dropped receipt without a send", "event_id", work.id, "reason", decision)
	}
	return decision != "", nil
}

func writePopulationEnvelope(event model.Event) (contracts.Envelope, error) {
	if _, ok := event.Payload.(events.DispatchWritePopulation); !ok || event.Project == "" ||
		event.IssueKey != nil || event.ArtifactID != nil || event.ProjectKey != nil || event.Notify {
		return contracts.Envelope{}, fmt.Errorf("coverage receipt requires a scoped receipt body and no owner")
	}
	body, err := json.Marshal(struct {
		model.Event
		Quiet bool `json:"quiet"`
	}{Event: event, Quiet: true})
	if err != nil {
		return contracts.Envelope{}, err
	}
	id := strconv.FormatInt(event.ID, 10)
	key := "dispatch-" + id
	item := contracts.Envelope{
		EventID: key, Source: "dispatch", SourceEventID: id,
		Topic: contracts.DispatchRecordSubject(event.Project, writePopulationScope, event.Type), DedupeKey: key,
		IssuedAt: event.CreatedAt.UnixMilli(), PayloadSummary: "Dispatch write population verified",
		Payload: string(body), TraceID: key,
	}
	return item, item.Validate()
}

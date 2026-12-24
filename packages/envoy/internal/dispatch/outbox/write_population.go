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
	writePopulationProjectLimit = 128
	writePopulationSendLimit    = 128
	writePopulationRetry        = 2 * time.Minute
	writePopulationSendBound    = 2 * time.Second
	writePopulationScope        = "coverage"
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
			if again || err != nil && !errors.Is(err, events.ErrWritePopulationOversize) {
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
	sent, deliveryErr := o.sendWritePopulations(ctx, hold)
	if sent >= writePopulationSendLimit {
		return true, deliveryErr
	}
	projects, err := writePopulationProjects(ctx, deps, to)
	if err != nil {
		return false, errors.Join(deliveryErr, err)
	}
	var appendErr error
	retryDay := false
	horizon := events.NewHorizon(deps.CoverageStore)
	for _, project := range projects {
		if ctx.Err() != nil || !deps.Publisher.Connected() || o.pastDeadline(hold) {
			return true, errors.Join(deliveryErr, appendErr, ctx.Err())
		}
		observed, err := events.ObserveDispatchWritePopulation(ctx, deps.CoverageStore, horizon, project, to)
		if err == nil {
			_, err = stageWritePopulation(ctx, deps, project, observed)
		}
		if err != nil {
			appendErr = errors.Join(appendErr, err)
			retryDay = retryDay || !errors.Is(err, events.ErrWritePopulationOversize)
		}
	}
	if len(projects) == 0 {
		return false, deliveryErr
	}
	sent, sendErr := o.sendWritePopulations(ctx, hold)
	return retryDay || sent >= writePopulationSendLimit, errors.Join(deliveryErr, appendErr, sendErr)
}

func writePopulationProjects(ctx context.Context, deps Deps, to time.Time) ([]string, error) {
	rows, err := deps.CoverageStore.Query(ctx, `select p.key from projects p
		where visibility = 'public' and not exists (
			select from dispatch_write_population_receipts r where r.covered_to = $1 and r.project_key = p.key)
		order by p.key limit $2`, to, writePopulationProjectLimit+1)
	if err != nil {
		return nil, fmt.Errorf("list the public projects for coverage: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the public projects for coverage: %w", err)
	}
	if len(projects) > writePopulationProjectLimit {
		return nil, fmt.Errorf("list the public projects for coverage: %w", events.ErrWritePopulationOversize)
	}
	return projects, nil
}

func stageWritePopulation(ctx context.Context, deps Deps, project string, observed events.DispatchWritePopulation) (int64, error) {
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
	var existing int64
	err = tx.QueryRow(ctx, `select event_id from dispatch_write_population_receipts where covered_to = $1 and project_key = $2`, observed.CoveredTo, project).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	written, err := deps.Broker.Append(ctx, tx, model.Event{
		Type: events.WritePopulationVerified, Actor: model.Actor{Kind: "system", ID: "dispatch"},
		Payload: events.DispatchWritePopulationRecord{Pending: true},
	})
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `insert into dispatch_write_population_receipts (event_id, project_key, covered_to, body)
		values ($1, $2, $3, $4)`, written.ID, project, observed.CoveredTo, observed)
	if err != nil {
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
}

func (o *Outbox) sendWritePopulations(ctx context.Context, hold fence) (int, error) {
	rows, err := o.deps.CoverageStore.Query(ctx, `select event_id, project_key from dispatch_write_population_receipts
		where not settled order by event_id limit $1`, writePopulationSendLimit)
	if err != nil {
		return 0, err
	}
	work, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (writePopulationWork, error) {
		var item writePopulationWork
		err := row.Scan(&item.id, &item.project)
		return item, err
	})
	if err != nil {
		return 0, err
	}
	for _, item := range work {
		if ctx.Err() != nil || !o.deps.Publisher.Connected() || o.pastDeadline(hold) {
			return writePopulationSendLimit, nil
		}
		if err := o.sendWritePopulation(ctx, hold, item); err != nil {
			return 0, fmt.Errorf("send coverage receipt %d: %w", item.id, err)
		}
	}
	return len(work), nil
}

func (o *Outbox) sendWritePopulation(ctx context.Context, hold fence, work writePopulationWork) error {
	ctx, cancel := context.WithTimeout(ctx, writePopulationSendBound)
	defer cancel()
	tx, err := o.deps.CoverageStore.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var visibility bool
	err = tx.QueryRow(ctx, `select visibility = 'public' from projects where key = $1 for share`, work.project).Scan(&visibility)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var event model.Event
	var payload events.DispatchWritePopulation
	var issued time.Time
	err = tx.QueryRow(ctx, `select e.created_at, r.body, clock_timestamp()
		from dispatch_write_population_receipts r join events e on e.id = r.event_id
		where r.event_id = $1 and not r.settled and r.project_key = $2
		  and e.type = $3 and e.issue_key is null and e.artifact_id is null and e.project_key is null
		for update of r`, work.id, work.project, events.WritePopulationVerified).Scan(&event.CreatedAt, &payload, &issued)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	decision := ""
	switch {
	case !visibility:
		decision = "project is not public"
	case !issued.Before(payload.ExpiresAt):
		decision = "coverage receipt expired before publication"
	}
	if decision != "" {
		if _, err := tx.Exec(ctx, `update events set publish_error = $2 where id = $1`, work.id, decision); err != nil {
			return err
		}
	} else {
		event.ID, event.Project, event.Type, event.Payload = work.id, work.project, events.WritePopulationVerified, payload
		event.Actor = model.Actor{Kind: "system", ID: "dispatch"}
		item, err := writePopulationEnvelope(event)
		if err != nil {
			return err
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
			return err
		}
		answer := window.PublishAsync(item)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-answer:
			if err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update events set published_at = clock_timestamp(), published_destinations = array[$2::text] where id = $1`, work.id, item.Topic); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `update dispatch_write_population_receipts set settled = true where event_id = $1`, work.id); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if decision != "" {
		o.deps.log().Warn("dispatch coverage: dropped receipt without a send", "event_id", work.id, "reason", decision)
	}
	return nil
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

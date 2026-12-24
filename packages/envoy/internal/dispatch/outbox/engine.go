//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const engineHeadsSQL = `
	select e.* from project_event_seq p
	cross join lateral (
		select event_id, issue_key, project, type, payload, created_at, next_attempt_at, attempt_count
		from engine_events
		where project = p.project and published_at is null
		order by event_seq limit 1
	) e
	where exists (select 1 from engine_events where published_at is null)`

const dueEngineHeadsSQL = `
	select event_id, issue_key, project, type, payload, created_at, attempt_count
	from (` + engineHeadsSQL + `) head
	where (next_attempt_at is null or next_attempt_at <= now())
	  and type <> all(coalesce($1::text[], '{}'))
	order by created_at, project limit $2`

type enginePublication struct {
	item    contracts.Envelope
	attempt int
	answer  <-chan error
}

type enginePass struct {
	scanEnd
	more bool
}

func (o *Outbox) publishEngineFacts(ctx context.Context, hold fence) enginePass {
	if o.pastDeadline(hold) {
		return enginePass{scanEnd: scanEnd{fenced: true}}
	}
	rows, err := o.deps.Store.Pool.Query(ctx, dueEngineHeadsSQL, o.deps.HoldPublishTypes, batchSize)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: read engine facts", "error", err)
		}
		return enginePass{scanEnd: scanEnd{failed: true}}
	}
	ready, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (enginePublication, error) {
		var publication enginePublication
		var issue *string
		var project, kind string
		var at time.Time
		item := &publication.item
		if err := row.Scan(&item.EventID, &issue, &project, &kind, &item.Payload, &at, &publication.attempt); err != nil {
			return enginePublication{}, err
		}
		if issue == nil {
			item.Topic = contracts.DispatchEngineProjectSubject(project, kind)
		} else {
			item.Topic = contracts.DispatchEngineSubject(project, *issue, kind)
		}
		item.Source, item.SourceEventID = "dispatch", strings.TrimPrefix(item.EventID, "dispatch-")
		item.DedupeKey, item.TraceID, item.IssuedAt = item.EventID, item.EventID, at.UnixMilli()
		return publication, nil
	})
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: read engine facts", "error", err)
		}
		return enginePass{scanEnd: scanEnd{failed: true}}
	}
	if len(ready) == 0 {
		return enginePass{}
	}
	window := o.deps.Publisher.WindowUntil(hold.Deadline)
	for i := range ready {
		if ctx.Err() != nil {
			break
		}
		ready[i].answer = window.PublishAsync(ready[i].item)
	}
	var pass enginePass
	var unavailable bool
	ids := make([]string, 0, len(ready))
	delays := make([]int32, 0, len(ready))
	failures := make([]string, 0, len(ready))
	for _, fact := range ready {
		if fact.answer == nil {
			break
		}
		var err error
		select {
		case err = <-fact.answer:
		case <-ctx.Done():
			continue
		}
		var failure string
		var delay int32
		switch {
		case err == nil:
			pass.more = true
		case errors.Is(err, bus.ErrWindowDeadline):
			pass.fenced = true
			continue
		case errors.Is(err, bus.ErrUnavailable):
			unavailable = true
			pass.failed = true
			continue
		default:
			failure = err.Error()
			reason := "failed"
			if errors.Is(err, bus.ErrRefused) {
				pass.more = true
				reason = "refused"
			} else {
				delay = int32(retry.Delay(fact.attempt+1) / time.Second)
				if errors.Is(err, bus.ErrPublishDenied) {
					reason = "denied"
				}
			}
			o.deps.countPublishFailure(reason)
			o.deps.log().Error("dispatch outbox: publish engine fact", "event_id", fact.item.EventID, "topic", fact.item.Topic, "error", err)
		}
		ids, delays, failures = append(ids, fact.item.EventID), append(delays, delay), append(failures, failure)
	}
	if unavailable && ctx.Err() == nil && !pass.fenced {
		pass.natsLost = window.Probe(probeTimeout) != nil
	}
	if len(ids) == 0 {
		return pass
	}
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	err = inHolderTransaction(record, o.deps, o.instance, func(tx pgx.Tx) ([]model.Event, error) {
		_, err := tx.Exec(record, `
			update engine_events e set
				published_at = case when r.delay = 0 then now() end,
				next_attempt_at = case when r.delay > 0 then now() + make_interval(secs => r.delay) end,
				publish_error = nullif(r.failure, ''),
				attempt_count = e.attempt_count + (r.delay > 0)::int
			from unnest($1::text[], $2::int[], $3::text[]) as r(id, delay, failure)
			where e.event_id = r.id and e.published_at is null`, ids, delays, failures)
		return nil, err
	})
	if err != nil {
		if errors.Is(err, errNotTheHolder) {
			pass.fenced = true
		} else {
			slog.Error("dispatch outbox: record engine fact publications", "error", err)
			pass.failed = true
		}
		pass.more = false
	} else if len(ready) == batchSize {
		pass.more = true
	}
	return pass
}

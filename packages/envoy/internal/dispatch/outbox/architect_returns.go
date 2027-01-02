package outbox

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const architectReturnsWakePayload = "outbox_architect_returns"

const reopenArchitectReturnsSQL = `
	with held as (
		select 1 from duty_holds
		where name = $1 and holder = $2 and expires_at > clock_timestamp()
		for share
	), pending as (
		select stream_id, stream_sequence, event_id, subject
		from public.outbox_architect_returns
		where processed_at is null and exists (select 1 from held)
		order by returned_at, stream_id, stream_sequence
		limit $3
	), returned_subjects as (
		select event_id, array_agg(subject) as subjects
		from pending
		group by event_id
	), legacy as (
		update public.events e set
			owed_keys = case when e.published_at is not null then ` + architectFactOnly + ` else e.owed_keys end,
			published_at = null,
			next_attempt_at = null,
			published_destinations = array(
				select d.subject
				from unnest(e.published_destinations) with ordinality as d(subject, position)
				where d.subject is null or d.subject <> all(r.subjects)
				order by d.position
			)
		from returned_subjects r
		where e.id = r.event_id and (select legacy_writes from public.event_delivery_rollout where one)
		returning e.id
	), state_reopened as (
		update public.event_delivery_state s set
			owed_keys = case when s.published_at is not null then ` + architectFactOnly + ` else s.owed_keys end,
			published_at = null,
			next_attempt_at = null,
			published_destinations = array(
				select d.subject
				from unnest(s.published_destinations) with ordinality as d(subject, position)
				where d.subject is null or d.subject <> all(r.subjects)
				order by d.position
			)
		from returned_subjects r
		where s.id = r.event_id and not (select legacy_writes from public.event_delivery_rollout where one)
		returning s.id
	), reopened as (
		select id from legacy
		union all
		select id from state_reopened
	), processed as (
		update public.outbox_architect_returns r set processed_at = now()
		from pending p join reopened e on e.id = p.event_id
		where r.stream_id = p.stream_id and r.stream_sequence = p.stream_sequence
		  and r.processed_at is null
		returning 1
	)
	select (select count(*) from processed), exists (select 1 from held)
`

func architectCustodyReady(ctx context.Context, db store.Queryer) (bool, error) {
	var ready bool
	err := db.QueryRow(ctx, `select to_regclass('public.outbox_architect_returns') is not null
		and to_regclass('public.outbox_architect_acceptances') is not null
		and exists (
			select from pg_catalog.pg_attribute
			where attrelid = to_regclass('public.outbox_architect_returns')
			  and attname = 'retry_reason' and not attisdropped
		)`).Scan(&ready)
	return ready, err
}

func (o *Outbox) reopenArchitectReturns(ctx context.Context, hold fence) (processed int, held bool, err error) {
	remaining := hold.Deadline().Sub(o.holdTime().Now())
	if remaining <= 0 {
		return 0, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, min(remaining, recordTimeout))
	defer cancel()
	if ready, err := architectCustodyReady(ctx, o.deps.Store.Pool); err != nil || !ready {
		return 0, err == nil, err
	}
	err = o.deps.Store.Pool.QueryRow(ctx, reopenArchitectReturnsSQL, publisherHold, o.instance, batchSize).Scan(&processed, &held)
	return processed, held, err
}

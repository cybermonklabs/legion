//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	copyRetention = 12 * time.Hour
	setAsideMost  = 100_000
)

const awaitedReceiptsQuery = `
with judged as materialized (
	select r.ctid as row, r.received_at,
		r.stream_epoch >= coalesce(p.stream_epoch, 0)
		and case when lost.repairable is not null then
			lost.repairable and not r.recovery_checked
			and not exists (select 1 from ci_event_parked k
				where k.delivery = r.delivery_guid and k.kind = r.kind and k.reason = 'no_handler')
			and not exists (
				select 1 from ci_receipt_debts prior
				where prior.stream_epoch = r.stream_epoch and prior.raw_stream = r.raw_stream and prior.repo = r.repo
					and prior.kind = r.kind and (r.kind <> 'status' or prior.head_sha = r.head_sha)
					and prior.object_id = r.object_id and prior.context = r.context and prior.attempt = r.attempt
					and (prior.status_created_at, coalesce(prior.status_id, 0)) is not distinct from (r.status_created_at, coalesce(r.status_id, 0))
					and prior.claimed_through > 0 and prior.claimed_through >= r.raw_seq)
		else
			not exists (select 1 from ci_event_parked k where k.delivery = r.delivery_guid and k.kind = r.kind)
			and not exists (select 1 from ci_event_parked k where k.stream_epoch = r.stream_epoch and k.stream_seq = r.raw_seq and k.delivery = '')
			and (r.received_at > now() - $4::interval or r.raw_stream = $1
				and (p.stream_epoch is null or r.stream_epoch > p.stream_epoch or r.raw_seq > p.last_applied_seq))
		end
		or exists (select 1 from ci_event_parked k
			where k.delivery = r.delivery_guid and k.kind = r.kind and k.reason = 'lock_conflict')
		as awaited
	from ci_receipt_debts r
	left join ci_event_positions p on p.worker = 0 and p.durable = case r.raw_stream when $1 then $2 else $3 end
	left join lateral (
		select bool_or(l.phase in ('waiting', 'ready')) as repairable from ci_loss_recovery l
		where l.stream_epoch = r.stream_epoch and r.raw_seq <= l.last_seq and (r.raw_seq >= l.first_seq or r.raw_stream = $1)
	) lost on true
)
select clock_timestamp(), (
	select j.received_at from (select row, received_at from judged where awaited order by received_at offset 0) j
	where ` + uncoveredRow + ` limit 1
), (select count(*) from (select 1 from judged j where not j.awaited and ` + uncoveredRow + ` limit $5) aside)`

const uncoveredRow = `exists (
		select 1 from ci_receipt_debts r
		join ci_receipt_uncovered u using (repo, head_sha, kind, object_id, context, attempt, stream_epoch, delivery_guid)
		where r.ctid = j.row offset 0)`

// ReadCIReceipts reads whether event-fed CI serves and, where it does, when the oldest receipt that
// the record still awaits was stored, and how many receipts nothing will cover, up to setAsideMost.
//
// One condition puts each receipt of ci_receipt_uncovered on one of the two sides. A receipt is
// awaited while the intake can still apply its message, which includes one parked for a lock
// conflict, since the intake replays that until it applies, or while the loss repair can still claim
// it by the conditions of rangeReceipts and claimExpiredReceipt. Every other one is set aside: the
// condition names what is awaited, so a new way to strand a receipt sets it aside with no change here.
//
// A receipt names the first place that its message can have in the stream, and another message can
// stand there. So a parked message counts by its place only where it names no delivery, as one that
// is no valid JSON.
//
// The condition comes first, since it reads small tables alone. Whether a receipt is uncovered needs
// its row of applied_deliveries, which is far too large to read whole, so that is asked by key, and
// only of the awaited receipts from the oldest up to the first uncovered one, and of those set aside
// up to the limit. Each `offset 0` keeps the planner from turning those reads by key into a join of
// the whole tables.
func ReadCIReceipts(ctx context.Context, pool *store.Pool) (store.CIReceipts, error) {
	var read store.CIReceipts
	var err error
	if read.Serving, err = Serving(ctx, pool); err != nil || !read.Serving {
		return read, err
	}
	err = pool.QueryRow(ctx, awaitedReceiptsQuery, cievidence.CopiesStream, copyPositionKey(cievidence.CopiesStream),
		copyPositionKey(bus.Stream), copyRetention, setAsideMost).Scan(&read.ReadAt, &read.Oldest, &read.SetAside)
	return read, err
}

-- 20261230053829_ci_copy_durable_delivery.up.sql
--
-- The copy lane's intake judges loss from what its durable delivers (writer generation 2). The copy
-- position keeps the last delivery a holder of the lane judged in an unbroken chain: its stream and
-- consumer sequences, its publish time, and the stream and consumer incarnation that delivered it
-- (delivered_seq, delivered_consumer_seq, delivered_at, delivered_epoch, delivered_consumer_created).
-- A holder that takes the lane judges its first delivery against that pair. A pair with no publish
-- time and consumer sequence 0 is a replacement's start whose bound was unknown when a watch saved
-- it. The position also keeps the spans an unattributable delivery jumped over that the lane still
-- waits on, each with the copies of it seen delivered so far (held_jumps), so a holder that stops
-- leaves them to the next.
--
-- A work range that the durable's proofs contain but whose applied gate fails is read from its own
-- copies' receipts (stage 1). Its position in those receipts (proved_after_raw,
-- proved_after_receipt, proved_after_guid) is its own, so stage 1 never moves the gated scan's
-- position (after_raw, after_receipt, after_guid).
--
-- No gap-table column and no function of the lane changes. Tables are altered in the order live
-- writers take them: a watch locks the position row, then inserts work rows.
alter table ci_event_positions add column delivered_seq bigint;
alter table ci_event_positions add column delivered_consumer_seq bigint;
alter table ci_event_positions add column delivered_at timestamptz;
alter table ci_event_positions add column delivered_epoch bigint;
alter table ci_event_positions add column delivered_consumer_created bigint;
alter table ci_event_positions add column held_jumps jsonb not null default '[]';

alter table ci_loss_recovery add column proved_after_raw bigint not null default 0;
alter table ci_loss_recovery add column proved_after_receipt bigint not null default 0;
alter table ci_loss_recovery add column proved_after_guid text not null default '';
alter table ci_loss_recovery add column request_retained_through bigint;
alter table ci_loss_recovery add column request_earliest_at timestamptz;
alter table ci_loss_recovery add column request_receipt_covered_at timestamptz;
alter table ci_loss_recovery add column request_receipt_covered_epoch bigint not null default 0;
alter table ci_loss_recovery add column request_receipt_window_incomplete boolean not null default false;

-- The first recorded prefix or purge supplies the request bound. If a guarded replacement also
-- recorded this range, its work row may hold the guard's watermark. The repair then takes the
-- request watermark from a live reading of the same epoch after the stream has passed the range.
with previous_authority as (
    select distinct on (l.id) l.id, g.gap_from as earliest_at
    from ci_loss_recovery l join ci_event_gaps g using (stream_epoch, first_seq, last_seq)
    where g.operator_purge or (g.reason = 'metadata_prefix' and not g.unmeasured and not g.durable_proved)
    order by l.id, g.id
)
update ci_loss_recovery l set request_retained_through = case when not exists (
        select 1 from ci_event_gaps g where (g.stream_epoch,g.first_seq,g.last_seq) = (l.stream_epoch,l.first_seq,l.last_seq)
        and g.reason = 'consumer_recreated') then l.retained_through end,
    request_earliest_at = previous_authority.earliest_at
from previous_authority where l.id = previous_authority.id;

-- Older watchers saved checkpoint work with an untyped gap, or without a gap when another row covered it.
-- A guarded replacement saves an exact replacement gap in the same transaction.
update ci_loss_recovery l
set request_retained_through = l.retained_through, request_earliest_at = l.earliest_at
where l.phase in ('waiting', 'ready') and l.request_earliest_at is null and not exists (
    select 1 from ci_event_gaps g
    where (g.stream_epoch,g.first_seq,g.last_seq) = (l.stream_epoch,l.first_seq,l.last_seq)
        and g.reason = 'consumer_recreated'
);

-- Carry forward an already checked receipt window only when its original coverage reached the request bound.
update ci_loss_recovery
set request_receipt_covered_at = receipt_covered_at, request_receipt_covered_epoch = receipt_covered_epoch
where phase = 'ready' and request_retained_through is not null and request_earliest_at >= earliest_at
    and receipt_covered_epoch > 0 and receipt_covered_at is not null;

-- The read role dispatch_reader reads the new columns, as it reads the rest of the CI lane; none
-- holds a credential, a key or a token.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (delivered_seq, delivered_consumer_seq, delivered_at, delivered_epoch, delivered_consumer_created, held_jumps)
        on public.ci_event_positions to dispatch_reader;
    grant select (proved_after_raw, proved_after_receipt, proved_after_guid, request_retained_through, request_earliest_at,
        request_receipt_covered_at, request_receipt_covered_epoch, request_receipt_window_incomplete)
        on public.ci_loss_recovery to dispatch_reader;
end
$$;

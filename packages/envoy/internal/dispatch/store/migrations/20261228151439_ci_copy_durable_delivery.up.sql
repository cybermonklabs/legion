-- The copy lane judges a lost copy by what its durable delivers. It keeps the
-- stream and consumer sequences of the last delivery it saw, so the next
-- holder can tell an unbroken consumer sequence (a copy the durable passed)
-- from a break (deliveries it did not see).
alter table ci_event_positions add column delivered_seq bigint;
alter table ci_event_positions add column delivered_consumer_seq bigint;
alter table ci_event_positions add column delivered_at timestamptz;
-- The anchor carries the stream and consumer it came from, so a writer that does
-- not know these columns cannot relabel it as a replacement consumer's delivery.
alter table ci_event_positions add column delivered_epoch bigint;
alter table ci_event_positions add column delivered_consumer_created bigint;
-- The spans the lane holds because an earlier reader may still deliver their
-- copies. Kept with the position, so the next holder records a span the one
-- that stopped held once no reader can deliver it.
alter table ci_event_positions add column held_jumps jsonb not null default '[]';
-- A range the durable itself proved lost needs no agreement from the stream's
-- metadata, whose replicas expire on their own timers.
alter table ci_loss_recovery add column durable_proved boolean not null default false;
-- A gap row the durable's deliveries proved names an exact range, and is never
-- widened: the copies between two proved ranges were delivered.
alter table ci_event_gaps add column durable_proved boolean not null default false;
-- The read role dispatch_reader reads the columns above, as it reads the rest of the CI lane
-- (20261224052013); none holds a credential, a key or a token. A grant takes no lock that a read or
-- a write of the table waits on.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (delivered_at, delivered_consumer_created, delivered_consumer_seq, delivered_epoch,
        delivered_seq, held_jumps) on public.ci_event_positions to dispatch_reader;
    grant select (durable_proved) on public.ci_loss_recovery to dispatch_reader;
    grant select (durable_proved) on public.ci_event_gaps to dispatch_reader;
end
$$;

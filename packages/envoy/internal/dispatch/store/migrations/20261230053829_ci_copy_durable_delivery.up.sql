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

-- The read role dispatch_reader reads the new columns, as it reads the rest of the CI lane; none
-- holds a credential, a key or a token.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (delivered_seq, delivered_consumer_seq, delivered_at, delivered_epoch, delivered_consumer_created, held_jumps)
        on public.ci_event_positions to dispatch_reader;
    grant select (proved_after_raw, proved_after_receipt, proved_after_guid)
        on public.ci_loss_recovery to dispatch_reader;
end
$$;

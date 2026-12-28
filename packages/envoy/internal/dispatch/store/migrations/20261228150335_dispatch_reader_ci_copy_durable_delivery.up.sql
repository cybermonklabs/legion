-- 20261228150335_dispatch_reader_ci_copy_durable_delivery.up.sql
--
-- 20261225165400_ci_copy_durable_delivery grants dispatch_reader the columns it adds. Its version
-- is below the newest that main held when the read role's cutover (20261224052013) merged, so a
-- database that ran it before the cutover loses those grants: the cutover ends every grant it does
-- not name. This migration, above that version, grants them again. A grant takes no lock that a
-- read or a write of the table waits on, and granting twice changes nothing.
do $$
declare
    present text[];
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    present := array(select attname::text from pg_catalog.pg_attribute
        where attrelid = to_regclass('public.ci_event_positions') and attnum > 0 and not attisdropped);
    if not ('held_jumps' = any (present)) then
        return;
    end if;
    grant select (delivered_at, delivered_consumer_created, delivered_consumer_seq, delivered_epoch,
        delivered_seq, held_jumps) on public.ci_event_positions to dispatch_reader;
    grant select (durable_proved) on public.ci_loss_recovery to dispatch_reader;
    grant select (durable_proved) on public.ci_event_gaps to dispatch_reader;
end
$$;

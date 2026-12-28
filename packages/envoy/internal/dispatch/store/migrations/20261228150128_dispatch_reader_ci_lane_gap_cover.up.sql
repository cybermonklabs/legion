-- 20261228150128_dispatch_reader_ci_lane_gap_cover.up.sql
--
-- 20261225054513_ci_lane_gap_cover grants dispatch_reader the tables and columns it adds. Its
-- version is below the newest that main held when the read role's cutover (20261224052013) merged,
-- so a database that ran it before the cutover loses those grants: the cutover ends every grant it
-- does not name. This migration, above that version, grants them again. A grant takes no lock that
-- a read or a write of the table waits on, and granting twice changes nothing.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    if to_regclass('public.ci_lane_receipt_first') is null then
        return;
    end if;
    grant select (generation, migrated_at) on public.ci_lane_receipt_first to dispatch_reader;
    grant select (published_at) on public.ci_lane_controls to dispatch_reader;
    grant select (known_at, known_status_created_at, known_status_id) on public.ci_commit_statuses to dispatch_reader;
    grant select (claim_versioned, read_attempts, status_created_at, status_id) on public.ci_receipt_debts to dispatch_reader;
    grant select (seq, stream_epoch) on public.ci_receipt_commits to dispatch_reader;
    grant select (ack_unproved_at, ledger_from) on public.ci_event_positions to dispatch_reader;
    grant select (unapplied_from, unmeasured) on public.ci_event_gaps to dispatch_reader;
    grant select (one, published_at) on public.ci_lane_copy_first to dispatch_reader;
end
$$;

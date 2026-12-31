-- 20261230053842_ci_copy_fetches.up.sql
--
-- The copies the CI copy lane fetched and has not yet acknowledged (writer generation 3), one row
-- per copy of the copy stream (stream_epoch, stream_seq). The lane writes a copy's row when it
-- fetches the copy and deletes it in the transaction that commits the copy's apply, so a row that
-- stays names a copy whose apply never committed. Once the copy durable's acknowledgement floor
-- passes such a row, the durable will not deliver its copy again, and unless its delivery's apply
-- was claimed with no hold pending (applied_deliveries) or the copy was parked, the lane records
-- that copy as lost, a proof of its own (reason fetched_not_applied), for the receipt-backed repair.
--
-- Expand-only: a release before this one neither writes nor reads the table, so two releases can
-- serve one database during a roll. Such a release, run after this one, leaves the rows unjudged
-- and records its lower generation in ci_lane_writers; this release's next watch then deletes them
-- unjudged and records their span as one observation of unknown extent per stream epoch
-- (fetch_ledger_unverified). The way back is an image rollback; no down migration.
create table ci_copy_fetches (
    stream_epoch bigint not null,
    stream_seq bigint not null,
    -- The copy's X-GitHub-Delivery and the kind of its subject; empty where the copy does not decode.
    delivery_guid text not null,
    kind text not null,
    published_at timestamptz not null,
    fetched_at timestamptz not null default now(),
    primary key (stream_epoch, stream_seq)
);

-- The read role dispatch_reader reads the table's columns, as it reads the rest of the CI lane;
-- none holds a credential, a key or a token.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (stream_epoch, stream_seq, delivery_guid, kind, published_at, fetched_at)
        on public.ci_copy_fetches to dispatch_reader;
end
$$;

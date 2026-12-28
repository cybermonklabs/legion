-- The copies the CI copy lane fetched and has not yet acknowledged, one row per copy of the copy
-- stream (stream_epoch, stream_seq). The lane writes a copy's row when it fetches the copy and
-- deletes it in the transaction that commits the copy's apply, so a row that stays names a copy
-- whose apply never committed. Once the copy durable's acknowledgement floor passes such a row, the
-- durable will not deliver its copy again, and unless its delivery's apply was claimed with no hold
-- pending (applied_deliveries) or the copy was parked, the lane records that copy as lost for the
-- receipt-backed repair.
--
-- Expand-only: a build before this one neither writes nor reads the table, so two builds can serve
-- one database during a roll. The way back is an image rollback; by hand, with no process of this
-- release serving: drop table ci_copy_fetches; delete from schema_migrations where version =
-- 20261228154113;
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

-- The read role dispatch_reader reads only the columns a migration grants it
-- (20261224052013_dispatch_reader_columns.up.sql). None of these columns holds a credential, a key,
-- a token or its hash, so each is granted here. This migration is numbered after that one, so in a
-- fresh database its grant comes after that migration's revoke.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (delivery_guid, fetched_at, kind, published_at, stream_epoch, stream_seq)
    on public.ci_copy_fetches to dispatch_reader;
end
$$;

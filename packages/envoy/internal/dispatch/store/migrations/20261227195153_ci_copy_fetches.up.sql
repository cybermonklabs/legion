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
-- 20261227195153;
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

-- The operators' read role reads every column: none holds a key, a token or its hash.
grant select (stream_epoch, stream_seq, delivery_guid, kind, published_at, fetched_at) on public.ci_copy_fetches to dispatch_reader;

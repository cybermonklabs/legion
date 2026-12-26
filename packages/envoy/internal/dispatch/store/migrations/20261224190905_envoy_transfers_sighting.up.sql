-- The sighting of the bucket of the sessions' transfer states (KV_envoy_transfers): its stream's
-- creation time and when Dispatch first saw it. Each pass of the maintenance sweep's pending-removal
-- step reads the stream's creation time and inserts the row at first sight, with on conflict do
-- nothing, so no later pass moves either time. Until the row exists a follow removal whose read finds
-- no bucket routes as no transfer; once it exists, a bucket that is absent or was created at another
-- time leaves the removal pending, until a person records the new creation time.
--
-- One row at most, under a constant key. The release before this one reads and writes nothing of
-- the table, so it rolls beside this one, and a rollback of the image needs no down migration.
--
-- Locks: every lock it takes is on the table it creates, which no transaction of the release
-- before reads or writes, so it waits for no other session.
create table envoy_transfers_sighting (
    id boolean primary key default true check (id),
    created_at timestamptz not null,
    sighted_at timestamptz not null default now()
);

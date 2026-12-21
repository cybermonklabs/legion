-- 20261221193100_legion_daemon_declarations.up.sql
-- owner: internal/dispatch/creationhold
--
-- One row per project whose Legion daemon has declared, on a request that callerIsProjectDaemon
-- accepted, the daemon API contract it reads (the Legion-Daemon-Contract header): the daemon term
-- of the creation hold (creationhold.Read) reads it beside legion_settings, which names the
-- daemons that count, and holds a document's first widened content while a named daemon has no
-- row, a null contract, a contract below the gate-blocks-from-dispatch entry's number, or a row
-- that no request renewed for two declaration periods.
--
-- - project is the project's key, as legion_settings.project is, with no foreign key: a row
--   outlives a removed setting or project, and only legion_settings decides which rows count.
-- - contract is the latest number declared, null for a request that carried no header.
-- - declared_at is when the stored number was first declared; renewed_at is when a request last
--   renewed the record. creationhold.Record writes both in one conditional upsert, and writes
--   renewed_at alone only once a fifth of the declaration period has passed since the last
--   renewal, so a daemon's every request does not write the row.
--
-- The table is new and additive: the release before this one neither reads nor writes it, and
-- serves beside this one while the release rolls. It holds no credential. Rolling back past it is
-- an image rollback alone and needs no SQL: the earlier build ignores the table.
create table legion_daemon_declarations (
    project text primary key,
    -- A daemon API contract number, which never nears 2^31.
    -- squawk-ignore prefer-bigint-over-int
    contract integer check (contract >= 0),
    declared_at timestamptz not null,
    renewed_at timestamptz not null
);

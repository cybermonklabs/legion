-- 20261217062940_key_fills.up.sql — where each key fill has got: one row per table that
-- store.FillKeys fills.
--
-- Each key migration (`*_rls_key_<table>.up.sql`) adds a table's key columns with no default and
-- a `before insert` trigger that sets them from the row's parent, so every row written from that
-- migration on is keyed by its writer's own insert, the release before's included. The rows stored
-- before it are keyed by store.FillKeys, which the boot runs in the background under the lease
-- key-fill, in committed batches by the table's primary-key keyset, never in a migration: a
-- migration is one transaction that a start applies before it serves, and a fill of a large table
-- is minutes to hours of row rewrites.
--
-- A row here is a table's place: cursor, the last keyset the fill took as a JSON array of its
-- columns' text ('' before the first batch); filled, the rows its batches keyed; and done_at, set by
-- the batch that found no row past the cursor. The fill reads its row `for update` in each batch's
-- own transaction, so two processes of a roll take different batches. store.FillKeys inserts the row
-- of each table it fills where none is here yet, so a later key slice registers a table in Go alone.
--
-- Class W of store.RowSecurityClasses: a cursor names a row of a project (an issue key, a session
-- id), so the read login loses the table in slice 11, and the request role keeps it as on main. Its
-- three policies are 20261217062941's.
--
-- This creates a new table. It reads, rewrites and refuses no existing row, and the release before
-- names it nowhere, so a rollback is an image rollback.
create table key_fills (
    table_name text primary key,
    cursor text not null default '',
    filled bigint not null default 0,
    done_at timestamptz
);

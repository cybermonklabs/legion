-- 20261225163050_key_fills.up.sql — how far the fill of each table's key columns has got.
--
-- A migration adds a table's key columns with no default and a trigger that sets them on each later
-- insert. store.FillKeys fills the rows stored before it, in the background after boot, under the
-- lease key-fill, in committed batches of a few blocks of the table's heap. A row here is one
-- table's place: next_block is the block that the next batch starts at; stale counts the rows that
-- the running walk over the table found to fill; filled counts them over every walk; and done_at is
-- set by the first walk that found none. A batch reads its row for update, so two processes take
-- different batches.
--
-- This makes a new table. It reads and changes no stored row, and the release before names it
-- nowhere, so a rollback is an image rollback.
create table key_fills (
    table_name text primary key,
    next_block bigint not null default 0,
    stale bigint not null default 0,
    filled bigint not null default 0,
    done_at timestamptz
);

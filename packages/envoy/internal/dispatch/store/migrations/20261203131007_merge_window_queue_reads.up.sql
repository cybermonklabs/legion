-- The start of the newest merge queue read recorded for each repository. The merge window locks
-- this row before it writes queue facts, so a late answer cannot replace a read that started later.
-- The previous release ignores this new table; nothing existing is read, locked or rewritten.
create table merge_window_queue_reads (
    repo text primary key,
    started timestamptz not null
);

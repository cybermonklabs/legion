-- 20261211013535_text_tree_builds.up.sql
-- One row for each build that reads display trees: its stamped build commit (the empty string for
-- an unstamped build), the display parser version it reads, and when it was first seen. A process
-- inserts its build at boot, without changing an existing row. The retention reads the newest other
-- build's version to keep the trees a rolling deploy or rollback reads.
--
-- This is a new table; the previous release never reads or writes it, so it rolls beside this one.
-- The census answers 0: no existing table is read or changed.
create table text_tree_builds (
    build_commit text primary key,
    version integer not null,
    first_seen timestamptz not null default now()
);

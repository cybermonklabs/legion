-- 20261211013535_text_tree_builds.up.sql
-- One row for each build that reads display trees: its stamped build commit (the empty string for
-- an unstamped build), the display parser version it reads, and when it last started. Every boot
-- inserts or updates its build's row. Retention reads the most recently started other build's
-- version to keep the trees a rolling deploy or rollback reads, and takes a process in
-- server_processes whose build has no row here as a build of unknown version.
--
-- This is a new table; the previous release never reads or writes it, so it rolls beside this one.
create table text_tree_builds (
    build_commit text primary key,
    version bigint not null,
    last_started timestamptz not null default now()
);

-- 20261230194435_merge_window_base_rewritten_at.up.sql
--
-- The time of a branch's last confirmed rewrite: a push whose event says it was forced, or that
-- creates or deletes the branch, or a move that GitHub proves. The regular file step reads the file
-- lists such a rewrite drops again. Only a list that an uncertain move alone left stale, one read
-- after rewritten_at, waits for the catch-up allowance (merge_window_file_bootstrap_budget), so a
-- later uncertain move does not send the lists that the rewrite dropped back to the allowance.
--
-- Additive: the release before names its columns of merge_window_base_force_pushes and never reads
-- this one, and a nullable column with no default is a catalog change that rewrites no row. The
-- reads take a row whose last move was confirmed as rewritten at its invalidated_at, so a row that
-- release writes, or wrote before this column, needs no backfill, and rollback is the image alone.
-- The catalog change holds merge_window_base_force_pushes ACCESS EXCLUSIVE for its catalog write,
-- and its wait for that lock stops at 3 s, so the table's reads and writes queue behind it no longer
-- than that.

set local lock_timeout = '3s';
alter table merge_window_base_force_pushes add column rewritten_at timestamptz;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (rewritten_at) on merge_window_base_force_pushes to dispatch_reader;
  end if;
end
$$;

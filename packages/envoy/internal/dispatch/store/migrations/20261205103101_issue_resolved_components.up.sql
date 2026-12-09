-- replaces: 20261205103101_issue_resolved_components.up.sql sha256:70fee2fefc35862a7cc48fd1ac2dc677d2b1182945a8be94f6204a4b076eaa23
-- 20261205103101_issue_resolved_components.up.sql — the deferred constraint triggers on
-- `issue_components` that keep 20261205103100's `issue_resolved` equal to its component owners.
--
-- An issue's component owner is the nearest issue of its own project on its chain, itself first,
-- that holds an `issue_components` row, so a row inserted or deleted, or moved to another issue,
-- can move the owner of the issue it is of and of every issue up to 32 links below it. Each
-- trigger recomputes that subtree through `issue_resolved_recompute`, the table's one writer, at
-- the commit of the writer's transaction and under the lock every writer of the table takes
-- (20261205103100 says why it is deferred and locked). A write of a row's `mode` or `reason`, or of
-- its members (`issue_component_members`), moves no owner: a reader reads those by the owner's key,
-- so no trigger follows them. The writer keeps to that too: api's writeIssueComponents updates the
-- row in place for an edit to `explicit` or `none` (an upsert on `issue_key`), so only an edit that
-- adds the issue's row or takes it away, to or from `inherit`, recomputes the subtree.
--
-- Locks and pre-deploy census: every statement here is a `set`, `create function` or
-- `create trigger`, so the pre-deploy census exempts this migration from
-- `pgmigrate.CensusTableLimit` (catalog-only: no row of any existing table is read or rewritten).
-- `create constraint trigger` takes SHARE ROW EXCLUSIVE on `issue_components` (waits for writers
-- only, never for readers), under a 500ms `lock_timeout` shorter than `deadlock_timeout`, and this
-- migration locks no other existing table. It is a migration of its own, apart from the triggers
-- on `issues`, so that no transaction holds the lock of one of the two tables while it waits for
-- the other's, behind a writer that writes them in the other order and waits on it. Between the
-- two migrations a write of `issue_components` fires no trigger, so the fill (20261205103102) waits
-- for every transaction older than its progress row, which this migration's commit precedes.
--
-- Projection, reader cutover, census comparison and rollback:
-- 20261205103100_issue_resolved.up.sql. Fill operation:
-- 20261205103102_issue_resolved_fill.up.sql. This migration's census answers `0`.

set local lock_timeout = '500ms';

create or replace function issue_components_issue_resolved() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    perform public.issue_resolved_recompute(array[new.issue_key], true);
  elsif tg_op = 'DELETE' then
    perform public.issue_resolved_recompute(array[old.issue_key], true);
  else
    perform public.issue_resolved_recompute(array[old.issue_key, new.issue_key], true);
  end if;
  return null;
end $$;

create constraint trigger issue_components_issue_resolved
  after insert or delete on issue_components
  deferrable initially deferred
  for each row
  execute function issue_components_issue_resolved();

create constraint trigger issue_components_issue_resolved_moved
  after update of issue_key on issue_components
  deferrable initially deferred
  for each row
  when (old.issue_key is distinct from new.issue_key)
  execute function issue_components_issue_resolved();

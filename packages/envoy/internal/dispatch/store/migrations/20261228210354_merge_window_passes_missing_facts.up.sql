-- 20261228210354_merge_window_passes_missing_facts.up.sql
--
-- The facts that the verdicts of the repository's last judgement lacked: a JSON object of judged_at,
-- when it was judged, and since, an object from each fact, as a Not judged title names it, to the
-- time from which it has been missing. The merge window's evaluator posts Not judged only for a fact
-- missing for its bound (mergewindow.GitHubReadBound), and its replicas take the passes in turn, so
-- the times are the repository's and not one process's.
--
-- Additive: the release before names its columns of merge_window_passes and never reads this one,
-- and a nullable column with no default is a catalog change that rewrites no row. A row that release
-- writes leaves the column as it was, and the evaluator drops times judged too long ago, so rollback
-- is the image alone. The catalog change holds merge_window_passes ACCESS EXCLUSIVE for its catalog
-- write.

alter table merge_window_passes add column missing_facts jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (missing_facts) on merge_window_passes to dispatch_reader;
  end if;
end
$$;

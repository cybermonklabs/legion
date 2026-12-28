-- 20261228201525_merge_window_passes_missing_since.up.sql
--
-- For each fact that the repository's last judgement could not read, the time from which it has
-- been missing: a JSON object from the fact, as a Not judged title names it, to an RFC 3339 time. The
-- merge window's evaluator posts Not judged only for a fact missing for its bound
-- (mergewindow.GitHubReadBound), and its replicas take the passes in turn, so the time is the
-- repository's and not one process's.
--
-- Additive: the release before names its columns of merge_window_passes and never reads this one,
-- and a nullable column with no default is a catalog change that rewrites no row. A row that release
-- writes leaves the column as it was. Rollback is the image alone. The catalog change holds
-- merge_window_passes ACCESS EXCLUSIVE for its catalog write.

alter table merge_window_passes add column missing_since jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (missing_since) on merge_window_passes to dispatch_reader;
  end if;
end
$$;

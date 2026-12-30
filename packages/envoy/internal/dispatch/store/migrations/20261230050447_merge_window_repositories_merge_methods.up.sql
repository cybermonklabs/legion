-- The merge methods that every pull_request rule of the rulesets GitHub enforces on a repository's
-- default branch allows, where any such rule names them (allowed_merge_methods), lower case and
-- sorted; null where none names any. delivery writes it with the other rule columns, from the copy
-- of the rulesets in merge_window_readiness_policy_fences, and the merge bot lands only where it
-- allows squash.
-- Rollout: a nullable column with no default, which rewrites no row and keeps every insert and
-- update of the release before this one valid; that release never reads it. The catalog change
-- holds merge_window_repositories ACCESS EXCLUSIVE for its catalog write.
alter table merge_window_repositories add column allowed_merge_methods text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (allowed_merge_methods) on public.merge_window_repositories to dispatch_reader;
  end if;
end
$$;

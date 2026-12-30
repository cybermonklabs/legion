-- Run by hand: it restores the body that compares the issues with the list of keys, with the same rights.
create or replace function public.dispatch_read_issue_rank_revisions(subjects text[]) returns table (issue_key text, revision bigint)
language sql stable strict parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_custom_plan
as $$
  select i.key, coalesce(r.revision, 0)
  from public.issues i
  left join public.delivery_rank_issue_revisions r on r.issue_key = i.key
  where i.key = any(subjects)
    and (not (select public.dispatch_request_role())
      or i.project_key in (select unnest((select public.dispatch_viewer_projects()))))
$$;
delete from schema_migrations where version = 20261230184821;

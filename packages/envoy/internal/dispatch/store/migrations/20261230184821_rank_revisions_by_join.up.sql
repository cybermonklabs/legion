-- 20261230184821_rank_revisions_by_join.up.sql - read the delivery-rank revisions of a long list faster.
--
-- The condition key = any(subjects) made PostgreSQL plan with every key of the list, and compare the entries of an index
-- of issues with the whole list. A join with the keys does neither. The function keeps its rights and its answers, but
-- for one: a key given twice has two rows here. Each caller gives a key once, and removing doubles would make a list of
-- all issues slow again.
--
-- Each call is still planned for its own keys: a generic plan expects ten, whatever their number.
create or replace function public.dispatch_read_issue_rank_revisions(subjects text[]) returns table (issue_key text, revision bigint)
language sql stable strict parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_custom_plan
as $$
  select i.key, coalesce(r.revision, 0)
  from unnest(subjects) asked(key)
  join public.issues i on i.key = asked.key
  left join public.delivery_rank_issue_revisions r on r.issue_key = i.key
  where not (select public.dispatch_request_role())
    or i.project_key in (select unnest((select public.dispatch_viewer_projects())))
$$;

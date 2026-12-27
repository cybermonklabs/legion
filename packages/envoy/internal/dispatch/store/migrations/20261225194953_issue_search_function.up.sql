-- PostgreSQL runs a text match against a row that a policy may hide only after the policy has admitted the row,
-- so dispatch_app cannot search issues_search. This searches it as the owner and returns only the keys of
-- issues the viewer can read; a caller reads their rows under the policy.
-- rows 100 is near what one word of a title or a specification matches. At the default of 1000, the planner joins
-- the keys of a few words to issues by reading all of issues.
create function public.dispatch_issue_search_keys(
  query tsquery,
  in_project text default null,
  most bigint default null
) returns setof text
language sql stable parallel safe security definer rows 100
set search_path = pg_catalog, public, pg_temp
as $$
  select i.key
  from public.issues i
  where i.search @@ query
    and (in_project is null or i.project_key = in_project)
    and (
      not (select public.dispatch_request_role())
      or i.project_key in (select unnest((select public.dispatch_viewer_projects())))
    )
  limit most
$$;

revoke execute on function public.dispatch_issue_search_keys(tsquery, text, bigint) from public;
grant execute on function public.dispatch_issue_search_keys(tsquery, text, bigint) to dispatch_app;

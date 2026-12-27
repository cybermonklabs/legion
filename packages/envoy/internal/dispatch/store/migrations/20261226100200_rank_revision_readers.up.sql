-- Rank scalars require a present readable subject without exposing the server's revision rows.
create function public.dispatch_read_issue_rank_revision(subject text) returns bigint
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select coalesce((select r.revision from public.delivery_rank_issue_revisions r where r.issue_key = i.key), 0)
  from public.issues i
  where i.key = subject
    and (not (select public.dispatch_request_role())
      or i.project_key = any((select public.dispatch_viewer_projects())::text[]))
$$;
revoke all on function public.dispatch_read_issue_rank_revision(text) from public, dispatch_row_limited;
grant execute on function public.dispatch_read_issue_rank_revision(text) to dispatch_app;

create function public.dispatch_read_project_rank_revision(subject text) returns bigint
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select coalesce((select r.revision from public.delivery_rank_project_revisions r where r.project_key = p.key), 0)
  from public.projects p
  where p.key = subject
    and (not (select public.dispatch_request_role())
      or p.key = any((select public.dispatch_viewer_projects())::text[]))
$$;
revoke all on function public.dispatch_read_project_rank_revision(text) from public, dispatch_row_limited;
grant execute on function public.dispatch_read_project_rank_revision(text) to dispatch_app;

-- Executor initialization checks even an unselected CASE arm's function ACL.
create function public.dispatch_issue_rank_revision(subject text) returns bigint
language plpgsql stable parallel safe security invoker
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if public.dispatch_request_role() then
    return public.dispatch_read_issue_rank_revision(subject);
  end if;
  return null;
end
$$;
grant execute on function public.dispatch_issue_rank_revision(text) to public;

create function public.dispatch_project_rank_revision(subject text) returns bigint
language plpgsql stable parallel safe security invoker
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if public.dispatch_request_role() then
    return public.dispatch_read_project_rank_revision(subject);
  end if;
  return null;
end
$$;
grant execute on function public.dispatch_project_rank_revision(text) to public;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.dispatch_read_issue_rank_revision(text),
      public.dispatch_read_project_rank_revision(text) from dispatch_reader;
  end if;
end
$$;

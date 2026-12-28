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

-- A list reads the scalars of all its subjects in one call, which reads the viewer's projects once. PostgreSQL's
-- generic plan expects ten subjects whatever their number, so each call is planned for its own.
create function public.dispatch_read_issue_rank_revisions(subjects text[]) returns table (issue_key text, revision bigint)
language sql stable strict parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_custom_plan
as $$
  select i.key, coalesce(r.revision, 0)
  from public.issues i
  left join public.delivery_rank_issue_revisions r on r.issue_key = i.key
  where i.key = any(subjects)
    and (not (select public.dispatch_request_role())
      or i.project_key = any((select public.dispatch_viewer_projects())::text[]))
$$;
revoke all on function public.dispatch_read_issue_rank_revisions(text[]) from public, dispatch_row_limited;
grant execute on function public.dispatch_read_issue_rank_revisions(text[]) to dispatch_app;

create function public.dispatch_read_project_rank_revisions(subjects text[]) returns table (project_key text, revision bigint)
language sql stable strict parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select p.key, coalesce(r.revision, 0)
  from public.projects p
  left join public.delivery_rank_project_revisions r on r.project_key = p.key
  where p.key = any(subjects)
    and (not (select public.dispatch_request_role())
      or p.key = any((select public.dispatch_viewer_projects())::text[]))
$$;
revoke all on function public.dispatch_read_project_rank_revisions(text[]) from public, dispatch_row_limited;
grant execute on function public.dispatch_read_project_rank_revisions(text[]) to dispatch_app;

-- Executor initialization checks even an unselected CASE arm's function ACL.
-- The right to call the reader decides, not the role: a role that no policy judges holds it and reads every number, and
-- a read login does not hold it and reads null.
create function public.dispatch_issue_rank_revision(subject text) returns bigint
language plpgsql stable parallel safe security invoker
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if has_function_privilege('public.dispatch_read_issue_rank_revision(text)'::regprocedure, 'execute') then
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
  if has_function_privilege('public.dispatch_read_project_rank_revision(text)'::regprocedure, 'execute') then
    return public.dispatch_read_project_rank_revision(subject);
  end if;
  return null;
end
$$;
grant execute on function public.dispatch_project_rank_revision(text) to public;

create function public.dispatch_issue_rank_revisions(subjects text[]) returns table (issue_key text, revision bigint)
language plpgsql stable strict parallel safe security invoker
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if has_function_privilege('public.dispatch_read_issue_rank_revisions(text[])'::regprocedure, 'execute') then
    return query select scalar.issue_key, scalar.revision from public.dispatch_read_issue_rank_revisions(subjects) scalar;
  end if;
end
$$;
grant execute on function public.dispatch_issue_rank_revisions(text[]) to public;

create function public.dispatch_project_rank_revisions(subjects text[]) returns table (project_key text, revision bigint)
language plpgsql stable strict parallel safe security invoker
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if has_function_privilege('public.dispatch_read_project_rank_revisions(text[])'::regprocedure, 'execute') then
    return query select scalar.project_key, scalar.revision from public.dispatch_read_project_rank_revisions(subjects) scalar;
  end if;
end
$$;
grant execute on function public.dispatch_project_rank_revisions(text[]) to public;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.dispatch_read_issue_rank_revision(text),
      public.dispatch_read_project_rank_revision(text),
      public.dispatch_read_issue_rank_revisions(text[]),
      public.dispatch_read_project_rank_revisions(text[]) from dispatch_reader;
  end if;
end
$$;

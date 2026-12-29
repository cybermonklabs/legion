-- 20261228185300_rank_revision_readers.up.sql - the delivery-rank revisions that a reader may see.
--
-- delivery_rank_issue_revisions and delivery_rank_project_revisions hold no project of their own, so a policy cannot
-- judge their rows. These functions answer the number of an issue or a project from its key: 0 where no change was
-- counted yet, and null, or no row in a list, where it does not exist or the reader does not see its project.
--
-- The four dispatch_read_ functions run as the tables' owner. They hold a request to dispatch_viewer_projects() and
-- answer every other caller for all projects, so they are closed to PUBLIC. A statement calls the four functions
-- without that prefix: PostgreSQL checks the right to call a function even in a CASE arm that it does not take, so
-- they ask for the right first, and a login without it gets null or no row in place of an error.
--
-- The file only adds functions and locks no table. Nothing calls them until a server uses them.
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
revoke execute on function public.dispatch_read_issue_rank_revision(text) from public;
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
revoke execute on function public.dispatch_read_project_rank_revision(text) from public;
grant execute on function public.dispatch_read_project_rank_revision(text) to dispatch_app;

-- A list reads the numbers of all its subjects in one call, which reads the viewer's projects once. PostgreSQL's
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
revoke execute on function public.dispatch_read_issue_rank_revisions(text[]) from public;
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
revoke execute on function public.dispatch_read_project_rank_revisions(text[]) from public;
grant execute on function public.dispatch_read_project_rank_revisions(text[]) to dispatch_app;

create function public.dispatch_issue_rank_revision(subject text) returns bigint
language plpgsql stable parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if has_function_privilege('public.dispatch_read_issue_rank_revision(text)'::regprocedure, 'execute') then
    return public.dispatch_read_issue_rank_revision(subject);
  end if;
  return null;
end
$$;

create function public.dispatch_project_rank_revision(subject text) returns bigint
language plpgsql stable parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if has_function_privilege('public.dispatch_read_project_rank_revision(text)'::regprocedure, 'execute') then
    return public.dispatch_read_project_rank_revision(subject);
  end if;
  return null;
end
$$;

create function public.dispatch_issue_rank_revisions(subjects text[]) returns table (issue_key text, revision bigint)
language plpgsql stable strict parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if has_function_privilege('public.dispatch_read_issue_rank_revisions(text[])'::regprocedure, 'execute') then
    return query select read.issue_key, read.revision from public.dispatch_read_issue_rank_revisions(subjects) read;
  end if;
end
$$;

create function public.dispatch_project_rank_revisions(subjects text[]) returns table (project_key text, revision bigint)
language plpgsql stable strict parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if has_function_privilege('public.dispatch_read_project_rank_revisions(text[])'::regprocedure, 'execute') then
    return query select read.project_key, read.revision from public.dispatch_read_project_rank_revisions(subjects) read;
  end if;
end
$$;

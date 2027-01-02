-- The last activity of an issue up to a moment: the time and the number of its newest event that holds no state of the
-- issue. A read at a past time works out updated_at and last_seq from it. They run as the tables' owner, because whoever
-- sees an issue gets its last activity, also where the newest event names something that the reader does not see. They
-- tell when and with which number, and nothing of what happened. They answer for any issue, so the statement that calls
-- them must have read the issue's row with the reader's rights. They are closed to PUBLIC and open to the request role
-- alone.
--
-- The file only adds functions and changes no row. Nothing calls them before this release, and a rollback is an image
-- rollback, which leaves them unused.
create function public.dispatch_issue_activity_time(issue text, moment timestamptz) returns timestamptz
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select max(e.created_at) from public.events e
   where e.issue_key = issue and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= moment
$$;
create function public.dispatch_issue_activity_seq(issue text, moment timestamptz) returns integer
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select max(e.seq) from public.events e
   where e.issue_key = issue and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= moment
$$;
revoke execute on function public.dispatch_issue_activity_time(text, timestamptz), public.dispatch_issue_activity_seq(text, timestamptz) from public;
grant execute on function public.dispatch_issue_activity_time(text, timestamptz), public.dispatch_issue_activity_seq(text, timestamptz) to dispatch_app;

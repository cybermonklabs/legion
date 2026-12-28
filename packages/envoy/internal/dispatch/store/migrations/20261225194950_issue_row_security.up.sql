-- Enabling row security takes the busy issues table's exclusive lock independently of role setup. It waits for each
-- open read and write of the table, and later ones wait behind it, so a try gives up after three seconds and the
-- runner tries again.
set local lock_timeout = '3s';

alter table public.issues enable row level security;

-- The first condition is the one under which dispatch_viewer_projects() lists every project, and each issue has
-- one, so it admits the same rows and spares each row the look into that list. The list is a subquery rather than
-- an array, because PostgreSQL hashes the one and compares a row with each entry of the other. The inner select
-- keeps the planner from running the function to guess how many rows unnest gives.
create policy issue_viewer on public.issues for all to dispatch_app
using (
  (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))
  or project_key in (select unnest((select public.dispatch_viewer_projects()))))
with check (
  (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))
  or project_key in (select unnest((select public.dispatch_viewer_projects()))));

create policy issue_other_logins on public.issues for all to public
using (not (select dispatch_request_role()))
with check (not (select dispatch_request_role()));

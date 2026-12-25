-- Enabling row security takes the busy issues table's exclusive lock independently of role setup.
alter table public.issues enable row level security;

create policy issue_viewer on public.issues for all to dispatch_app
using (project_key = any((select dispatch_viewer_projects())::text[]))
with check (project_key = any((select dispatch_viewer_projects())::text[]));

create policy issue_other_logins on public.issues for all to public
using (not (select dispatch_request_role()))
with check (not (select dispatch_request_role()));

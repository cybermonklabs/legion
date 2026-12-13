set local lock_timeout = '20s';

create policy viewer_project_gate on public.events as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_session_content_visible(case when payload->>'target' like 'session:%' then substr(payload->>'target', 9) else payload->>'session_id' end))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_session_content_visible(case when payload->>'target' like 'session:%' then substr(payload->>'target', 9) else payload->>'session_id' end))));

create policy viewer_project on public.events as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

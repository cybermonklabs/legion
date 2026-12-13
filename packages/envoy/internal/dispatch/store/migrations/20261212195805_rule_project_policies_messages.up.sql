set local lock_timeout = '16s';

create policy viewer_project_gate on public.messages as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, case when issue_key is null then source_project end], null) and (issue_key is not null or source_project is null or public.dispatch_message_visible(id, author, target, in_reply_to))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, case when issue_key is null then source_project end], null) and (issue_key is not null or source_project is null or public.dispatch_message_visible(id, author, target, in_reply_to))));

create policy viewer_project on public.messages as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or (issue_key is null and source_project is not null))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or (issue_key is null and source_project is not null))));

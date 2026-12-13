set local lock_timeout = '16s';

create policy viewer_project_gate on public.issue_links as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, target_rule_project], null) and (rule_project is not null or public.dispatch_issue_visible(issue_key))
		and (target_rule_project is not null or public.dispatch_issue_visible(target_key))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, target_rule_project], null) and (rule_project is not null or public.dispatch_issue_visible(issue_key))
		and (target_rule_project is not null or public.dispatch_issue_visible(target_key))));

create policy viewer_project on public.issue_links as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null));

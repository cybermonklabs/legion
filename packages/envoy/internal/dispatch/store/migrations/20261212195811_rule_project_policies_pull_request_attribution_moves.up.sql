
create policy viewer_project_gate on public.pull_request_attribution_moves as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project], null) and case when from_key is null and to_key is null then public.dispatch_repo_visible(repo)
		else (from_key is null or from_rule_project is not null or public.dispatch_issue_visible(from_key))
			and (to_key is null or to_rule_project is not null or public.dispatch_issue_visible(to_key)) end))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project], null) and case when from_key is null and to_key is null then public.dispatch_repo_visible(repo)
		else (from_key is null or from_rule_project is not null or public.dispatch_issue_visible(from_key))
			and (to_key is null or to_rule_project is not null or public.dispatch_issue_visible(to_key)) end));

create policy viewer_project on public.pull_request_attribution_moves as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null));

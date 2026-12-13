set local lock_timeout = '16s';

create policy viewer_project_gate on public.document_block_texts as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.document_block_texts as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

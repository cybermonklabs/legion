
create policy viewer_project_gate on public.embedding_window_states as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(public.dispatch_uuid_of(split_part(owner_key, '/', 2))))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(public.dispatch_uuid_of(split_part(owner_key, '/', 2))))));

create policy viewer_project on public.embedding_window_states as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

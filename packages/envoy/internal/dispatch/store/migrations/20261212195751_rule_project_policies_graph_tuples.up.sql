set local lock_timeout = '23s';

create policy viewer_project_gate on public.graph_tuples as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project, from_check_rule_project, to_check_rule_project], null) and (case when from_kind in ('supertag', 'attribute', 'lens_kind') then (select public.dispatch_viewer_has_a_party())
		when from_kind = 'result' then case when from_rule_project is not null and from_check_rule_project is not null then true
			else public.dispatch_result_missing_visible(from_id, from_rule_project, from_check_rule_project) end
		when from_rule_project is not null then true
		when from_kind in ('message', 'message_block') then public.dispatch_node_source_visible(from_kind, from_id, from_source_rule_project, (select public.dispatch_viewer_projects()))
		else public.dispatch_tuple_end_visible(from_kind, from_id) end) and (case when to_kind = 'value' then true when to_kind in ('supertag', 'attribute', 'lens_kind') then (select public.dispatch_viewer_has_a_party())
		when to_kind = 'result' then case when to_rule_project is not null and to_check_rule_project is not null then true
			else public.dispatch_result_missing_visible(to_id, to_rule_project, to_check_rule_project) end
		when to_rule_project is not null then true
		when to_kind in ('message', 'message_block') then public.dispatch_node_source_visible(to_kind, to_id, to_source_rule_project, (select public.dispatch_viewer_projects()))
		else public.dispatch_tuple_end_visible(to_kind, to_id) end)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project, from_check_rule_project, to_check_rule_project], null) and (case when from_kind in ('supertag', 'attribute', 'lens_kind') then (select public.dispatch_viewer_has_a_party())
		when from_kind = 'result' then case when from_rule_project is not null and from_check_rule_project is not null then true
			else public.dispatch_result_missing_visible(from_id, from_rule_project, from_check_rule_project) end
		when from_rule_project is not null then true
		when from_kind in ('message', 'message_block') then public.dispatch_node_source_visible(from_kind, from_id, from_source_rule_project, (select public.dispatch_viewer_projects()))
		else public.dispatch_tuple_end_visible(from_kind, from_id) end) and (case when to_kind = 'value' then true when to_kind in ('supertag', 'attribute', 'lens_kind') then (select public.dispatch_viewer_has_a_party())
		when to_kind = 'result' then case when to_rule_project is not null and to_check_rule_project is not null then true
			else public.dispatch_result_missing_visible(to_id, to_rule_project, to_check_rule_project) end
		when to_rule_project is not null then true
		when to_kind in ('message', 'message_block') then public.dispatch_node_source_visible(to_kind, to_id, to_source_rule_project, (select public.dispatch_viewer_projects()))
		else public.dispatch_tuple_end_visible(to_kind, to_id) end)));

create policy viewer_project on public.graph_tuples as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null));

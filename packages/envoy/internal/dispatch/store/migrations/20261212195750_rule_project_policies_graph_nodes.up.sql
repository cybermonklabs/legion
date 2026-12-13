set local lock_timeout = '23s';

create policy viewer_project_gate on public.graph_nodes as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[case when kind in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'lens', 'risk', 'constraint', 'interaction') then project_key when kind in ('result', 'ask_block', 'comment_block', 'message_block') then rule_project when kind = 'component' then split_part(id, '/', 1) end, case when kind = 'result' then check_rule_project end], null) and case
		when kind in ('supertag', 'attribute', 'lens_kind') or (kind = 'interaction' and project_key is null)
			or (kind = 'constraint' and project_key is null and parties is null) then (select public.dispatch_viewer_has_a_party())
		when kind = 'result' and (rule_project is not null or check_rule_project is not null)
			then case when rule_project is not null and check_rule_project is not null then true else public.dispatch_result_missing_visible(id, rule_project, check_rule_project) end
		when kind = 'message' and project_key is null and source_rule_project is not null then (parties is not null and public.dispatch_party_visible(parties) and (select public.dispatch_viewer_projects()) @> array[source_rule_project])
		when kind = 'message_block' and rule_project is null then public.dispatch_node_source_visible(kind, id, source_rule_project, (select public.dispatch_viewer_projects()))
		else true end))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[case when kind in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'lens', 'risk', 'constraint', 'interaction') then project_key when kind in ('result', 'ask_block', 'comment_block', 'message_block') then rule_project when kind = 'component' then split_part(id, '/', 1) end, case when kind = 'result' then check_rule_project end], null) and case
		when kind in ('supertag', 'attribute', 'lens_kind') or (kind = 'interaction' and project_key is null)
			or (kind = 'constraint' and project_key is null and parties is null) then (select public.dispatch_viewer_has_a_party())
		when kind = 'result' and (rule_project is not null or check_rule_project is not null)
			then case when rule_project is not null and check_rule_project is not null then true else public.dispatch_result_missing_visible(id, rule_project, check_rule_project) end
		when kind = 'message' and project_key is null and source_rule_project is not null then (parties is not null and public.dispatch_party_visible(parties) and (select public.dispatch_viewer_projects()) @> array[source_rule_project])
		when kind = 'message_block' and rule_project is null then public.dispatch_node_source_visible(kind, id, source_rule_project, (select public.dispatch_viewer_projects()))
		else true end));

create policy viewer_project on public.graph_nodes as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and ((kind in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'lens', 'risk', 'constraint', 'interaction') and project_key is not null)
		or kind in ('component', 'supertag', 'attribute', 'lens_kind')
		or (kind = 'interaction' and project_key is null)
		or (kind = 'constraint' and project_key is null and parties is null)
		or (kind = 'result' and (rule_project is not null or check_rule_project is not null))
		or (kind in ('ask_block', 'comment_block') and rule_project is not null) or kind = 'message_block'
		or (kind = 'message' and project_key is null and parties is not null and source_rule_project is not null))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and ((kind in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'lens', 'risk', 'constraint', 'interaction') and project_key is not null)
		or kind in ('component', 'supertag', 'attribute', 'lens_kind')
		or (kind = 'interaction' and project_key is null)
		or (kind = 'constraint' and project_key is null and parties is null)
		or (kind = 'result' and (rule_project is not null or check_rule_project is not null))
		or (kind in ('ask_block', 'comment_block') and rule_project is not null) or kind = 'message_block'
		or (kind = 'message' and project_key is null and parties is not null and source_rule_project is not null))));

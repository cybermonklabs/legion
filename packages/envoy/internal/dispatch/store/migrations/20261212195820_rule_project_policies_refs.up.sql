set local lock_timeout = '16s';

create policy viewer_project_gate on public.refs as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project, from_source_rule_project, to_source_rule_project, to_check_rule_project], null) and (case when from_rule_project is not null then true
		when from_source_rule_project is not null then public.dispatch_message_party_visible(case when from_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then from_id::uuid end)
		when from_kind in ('comment', 'ask', 'message', 'artifact') then public.dispatch_ref_from_visible(from_kind, from_id)
		else (select public.dispatch_viewer_open()) end) and (case when to_kind = 'result' then case when to_rule_project is not null and to_check_rule_project is not null then true
			else public.dispatch_result_missing_visible(to_id, to_rule_project, to_check_rule_project) end
		when to_rule_project is not null then true
		when to_source_rule_project is not null then public.dispatch_message_party_visible((select case when addressed.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then addressed.id::uuid end
			from (select case when to_kind = 'message_block' then split_part(split_part(to_id, '#', 1), '/', 2) else to_id end as id offset 0) addressed))
		when to_kind in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'component', 'comment_block', 'ask_block', 'message_block', 'result') then public.dispatch_ref_to_visible(to_kind, to_id, (select public.dispatch_viewer_projects()))
		else (select public.dispatch_viewer_open()) end)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project, from_source_rule_project, to_source_rule_project, to_check_rule_project], null) and (case when from_rule_project is not null then true
		when from_source_rule_project is not null then public.dispatch_message_party_visible(case when from_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then from_id::uuid end)
		when from_kind in ('comment', 'ask', 'message', 'artifact') then public.dispatch_ref_from_visible(from_kind, from_id)
		else (select public.dispatch_viewer_open()) end) and (case when to_kind = 'result' then case when to_rule_project is not null and to_check_rule_project is not null then true
			else public.dispatch_result_missing_visible(to_id, to_rule_project, to_check_rule_project) end
		when to_rule_project is not null then true
		when to_source_rule_project is not null then public.dispatch_message_party_visible((select case when addressed.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then addressed.id::uuid end
			from (select case when to_kind = 'message_block' then split_part(split_part(to_id, '#', 1), '/', 2) else to_id end as id offset 0) addressed))
		when to_kind in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'component', 'comment_block', 'ask_block', 'message_block', 'result') then public.dispatch_ref_to_visible(to_kind, to_id, (select public.dispatch_viewer_projects()))
		else (select public.dispatch_viewer_open()) end)));

create policy viewer_project on public.refs as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null));

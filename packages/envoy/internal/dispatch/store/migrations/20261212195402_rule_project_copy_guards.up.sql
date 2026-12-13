set local lock_timeout = '500ms';

create function public.dispatch_rule_project_install_guards() returns void
language plpgsql set search_path = pg_catalog, public
as $install$
declare
	fn record;
	body text;
	guard text;
begin
	for fn in select p.oid, p.proname, p.prosrc from pg_proc p
		where p.pronamespace='public'::regnamespace and p.pronargs=0 and p.proname in
		('comments_watermark', 'comment_side_table_watermark', 'delivery_pull_requests_changed',
		'document_edit_notices_notify', 'document_search_items_queue', 'pull_request_heads_older_read',
		'pull_request_heads_unread_write', 'search_coverage_issue_classes', 'graph_tuples_question_revisions') loop
		if fn.proname = 'graph_tuples_question_revisions' then
			guard := ' if tg_op = ''UPDATE'' and (to_jsonb(old) - public.dispatch_rule_project_columns(tg_table_name)) is not distinct from (to_jsonb(new) - public.dispatch_rule_project_columns(tg_table_name)) and to_jsonb(old) is distinct from to_jsonb(new) and (pg_trigger_depth() > 1 or current_setting(''role'') <> ''dispatch_app'') and public.dispatch_rule_project_writing() then return null; end if; ';
		else
			guard := ' if tg_op = ''UPDATE'' and public.dispatch_rule_project_own_copy_update(tg_table_name, to_jsonb(old), to_jsonb(new)) then ' ||
				case when fn.proname in ('pull_request_heads_older_read', 'pull_request_heads_unread_write') then 'return new;' else 'return null;' end || ' end if; ';
		end if;
		body := regexp_replace(fn.prosrc, '\mbegin\M', 'begin ' || guard, 'i');
		body := replace(body, 'to_jsonb(old) - ignored', 'to_jsonb(old) - ignored - public.dispatch_rule_project_columns(tg_table_name)');
		body := replace(body, 'to_jsonb(new) - ignored', 'to_jsonb(new) - ignored - public.dispatch_rule_project_columns(tg_table_name)');
		execute replace(pg_get_functiondef(fn.oid), fn.prosrc, body);
	end loop;
end $install$;

select public.dispatch_rule_project_install_guards();
drop function public.dispatch_rule_project_install_guards();

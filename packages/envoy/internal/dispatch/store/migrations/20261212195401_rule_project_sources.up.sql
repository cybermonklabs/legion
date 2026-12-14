set local lock_timeout = '500ms';

lock table public.artifacts, public.asks, public.check_results, public.comments, public.document_blocks,
	public.events, public.going_requests, public.issues, public.messages, public.pull_request_heads,
	public.workflow_nodes, public.workflow_tuples in share row exclusive mode;

create function public.dispatch_rule_project_edges()
returns table (source_table text, table_name text, copies text[], predicate text)
language sql immutable security invoker set search_path = pg_catalog, public
begin atomic
	with edges(source_table,table_name,copies,predicate) as (
	select 'issues', v.name, array['rule_project'], format('l.%I = ($1->>''key'')', v.key)
	from (values ('artifacts', 'issue_key'), ('asks', 'issue_key'), ('comments', 'issue_key'),
		('comment_watermarks', 'issue_key'), ('question_owner_revisions', 'issue_key'),
		('check_results', 'issue_key'), ('design_gates', 'issue'), ('embedding_issue_sources', 'key'),
		('handoffs', 'issue_key'), ('issue_components', 'issue_key'), ('issue_external_links', 'issue_key'),
		('issue_role_holders', 'issue_key'), ('issue_role_session_holders', 'issue_key'), ('issue_sessions', 'issue_key'),
		('search_coverage_issues', 'key'), ('search_text_versions_spec', 'id'), ('user_issue_state', 'issue_key'),
		('messages', 'issue_key'), ('delivery_pull_requests', 'issue_key'), ('pull_request_heads', 'issue_key')) v(name, key)
	union all
	select 'artifacts', v.name, array['rule_project'], 'l.artifact_id = ($1->>''id'')::uuid'
	from unnest(array['artifact_reviews', 'artifact_versions', 'artifact_retirements', 'block_refs', 'decision_keeps',
		'doc_ask_block_authors', 'doc_checkpoints', 'doc_closed_edit_sources', 'doc_conditional_edit_queue',
		'doc_pending_authors', 'doc_retired_clients', 'doc_snapshots', 'doc_updates', 'document_block_texts',
		'document_block_versions', 'document_blocks', 'document_edit_notices', 'document_indexed_versions',
		'document_search', 'question_document_revisions', 'question_version_revisions',
		'reference_excerpt_freshness', 'reference_excerpt_owed', 'user_document_reads',
		'asks', 'comments', 'comment_watermarks', 'question_owner_revisions']) v(name)
	union all
	select 'asks', v.name, array['rule_project'], 'l.ask_id = ($1->>''id'')::uuid'
	from unnest(array['ask_block_refs', 'ask_block_state', 'ask_block_texts', 'ask_blocks', 'ask_followers', 'ask_rewrites', 'user_ask_snooze']) v(name)
	union all
	select 'comments', v.name, array['rule_project'], 'l.comment_id = ($1->>''id'')::uuid'
	from unnest(array['comment_block_refs', 'comment_block_state', 'comment_block_texts', 'comment_blocks',
		'comment_deliveries', 'comment_fallback_copies', 'comment_mentions', 'comment_thread_follows', 'post_body_history']) v(name)
	union all
	select 'messages', v.name, array['rule_project'], 'l.message_id = ($1->>''id'')::uuid'
	from unnest(array['message_block_refs', 'message_block_state', 'message_blocks', 'message_deliveries',
		'message_send_request_keys', 'user_agent_thread_dismissed', 'post_body_history']) v(name)
	union all
	select 'events', v.name, array['rule_project'], 'l.event_id = ($1->>''id'')::bigint'
	from unnest(array['event_write_ids', 'outbox_role_copy_expiries', 'outbox_role_undelivered_notes', 'project_access_changes']) v(name)
	union all
	select 'going_requests', v.name, array['rule_project'], 'l.request_id = ($1->>''id'')::uuid'
	from unnest(array['going_events', 'going_request_posts']) v(name)
	union all
	select 'pull_request_heads', v.name, array['rule_project'], 'l.repo = ($1->>''repo'') and l.number = ($1->>''number'')::integer'
	from unnest(array['pull_request_reads_owed', 'pull_request_texts']) v(name)
	union all
	select * from (values
		('issues', 'issue_links', array['rule_project'], 'l.issue_key = ($1->>''key'')'),
		('issues', 'issue_links', array['target_rule_project'], 'l.target_key = ($1->>''key'')'),
		('issues', 'check_results', array['rule_project'], 'l.check_issue_key = ($1->>''key'')'),
		('issues', 'events', array['rule_project'], 'l.project_key is null and l.issue_key = ($1->>''key'')'),
		('issues', 'workflow_nodes', array['rule_project'], 'l.attributes->>''issue'' = ($1->>''key'') or (l.attributes->>''issue'' is null and (select w.to_id from public.workflow_tuples w where w.from_kind=l.kind and w.from_id=l.id and w.kind=''part_of'' and w.to_kind=''issue'' order by w.seq desc limit 1) = ($1->>''key''))'),
		('issues', 'search_term_queue', array['rule_project'], 'l.issue_key = ($1->>''key'')'),
		('issues', 'write_suggestions', array['rule_project'], 'l.source_ask_id is null and l.source_issue_key = ($1->>''key'')'),
		('issues', 'priority_tuples', array['from_rule_project'], 'l.from_kind=''issue'' and l.from_id = ($1->>''key'')'),
		('issues', 'priority_tuples', array['to_rule_project'], 'l.to_kind=''issue'' and l.to_id = ($1->>''key'')'),
		('issues', 'pull_request_attribution_moves', array['from_rule_project'], 'l.from_key = ($1->>''key'')'),
		('issues', 'pull_request_attribution_moves', array['to_rule_project'], 'l.to_key = ($1->>''key'')'),
		('issues', 'refs', array['to_rule_project'], 'l.to_kind=''issue'' and l.to_id = ($1->>''key'')'),
		('artifacts', 'definitions', array['rule_project'], 'l.ask_id is null and l.artifact_id = ($1->>''id'')::uuid'),
		('artifacts', 'events', array['rule_project'], 'l.project_key is null and l.issue_key is null and (l.artifact_id = ($1->>''id'')::uuid or (l.artifact_id is null and l.type=''references.published'' and public.dispatch_uuid_of(l.payload->>''artifact_id'') = ($1->>''id'')::uuid))'),
		('artifacts', 'search_term_queue', array['rule_project'], 'l.issue_key is null and l.artifact_id = ($1->>''id'')::uuid'),
		('artifacts', 'write_suggestions', array['rule_project'], 'l.source_ask_id is null and l.source_issue_key is null and l.source_artifact_id = ($1->>''id'')::uuid'),
		('artifacts', 'embedding_window_states', array['rule_project'], 'l.kind=''document_block'' and public.dispatch_uuid_of(l.owner_key) = ($1->>''id'')::uuid'),
		('artifacts', 'refs', array['from_rule_project'], 'l.from_kind=''artifact'' and public.dispatch_uuid_of(l.from_id) = ($1->>''id'')::uuid'),
		('artifacts', 'refs', array['to_rule_project'], 'l.to_kind=''artifact'' and l.to_id = ($1->>''ref_key'')'),
		('document_blocks', 'refs', array['to_rule_project'], 'l.to_kind=''block'' and l.to_id = ($1->>''node_id'')'),
		('asks', 'definitions', array['rule_project'], 'l.ask_id = ($1->>''id'')::uuid'),
		('asks', 'write_suggestions', array['rule_project'], 'l.source_ask_id = ($1->>''id'')::uuid'),
		('asks', 'embedding_window_states', array['rule_project'], 'l.kind=''ask_part'' and public.dispatch_uuid_of(split_part(l.owner_key,''/'',2)) = ($1->>''id'')::uuid'),
		('asks', 'refs', array['from_rule_project'], 'l.from_kind=''ask'' and public.dispatch_uuid_of(l.from_id) = ($1->>''id'')::uuid'),
		('asks', 'refs', array['to_rule_project'], '(l.to_kind=''ask'' and public.dispatch_uuid_of(l.to_id) = ($1->>''id'')::uuid) or (l.to_kind=''ask_block'' and public.dispatch_uuid_of(split_part(split_part(l.to_id,''#'',1),''/'',2)) = ($1->>''id'')::uuid)'),
		('comments', 'kept_delivery_expiries', array['rule_project'], 'l.post_kind=''comment'' and l.post_id = ($1->>''id'')::uuid'),
		('comments', 'embedding_window_states', array['rule_project'], 'l.kind=''comment_block'' and public.dispatch_uuid_of(split_part(l.owner_key,''/'',2)) = ($1->>''id'')::uuid'),
		('comments', 'refs', array['from_rule_project'], 'l.from_kind=''comment'' and public.dispatch_uuid_of(l.from_id) = ($1->>''id'')::uuid'),
		('comments', 'refs', array['to_rule_project'], '(l.to_kind=''comment'' and public.dispatch_uuid_of(l.to_id) = ($1->>''id'')::uuid) or (l.to_kind=''comment_block'' and public.dispatch_uuid_of(split_part(split_part(l.to_id,''#'',1),''/'',2)) = ($1->>''id'')::uuid)'),
		('messages', 'kept_delivery_expiries', array['rule_project'], 'l.post_kind=''message'' and l.post_id = ($1->>''id'')::uuid'),
		('messages', 'embedding_window_states', array['rule_project'], 'l.kind=''message_block'' and public.dispatch_uuid_of(split_part(l.owner_key,''/'',2)) = ($1->>''id'')::uuid'),
		('messages', 'search_term_queue', array['rule_project'], 'l.issue_key is null and l.artifact_id is null and l.kind=''message'' and l.item_id = ($1->>''id'')::uuid'),
		('messages', 'events', array['rule_project'], 'l.project_key is null and l.issue_key is null and l.artifact_id is null and l.type like ''message.%'' and public.dispatch_uuid_of(coalesce(l.payload->>''message_id'', l.payload->>''id'')) = ($1->>''id'')::uuid'),
		('messages', 'refs', array['from_rule_project'], 'l.from_kind=''message'' and public.dispatch_uuid_of(l.from_id) = ($1->>''id'')::uuid'),
		('messages', 'refs', array['to_rule_project'], '(l.to_kind=''message'' and public.dispatch_uuid_of(l.to_id) = ($1->>''id'')::uuid) or (l.to_kind=''message_block'' and public.dispatch_uuid_of(split_part(split_part(l.to_id,''#'',1),''/'',2)) = ($1->>''id'')::uuid)'),
		('messages', 'graph_nodes', array['source_rule_project'], '(l.kind=''message'' and public.dispatch_uuid_of(l.id) = ($1->>''id'')::uuid) or (l.kind=''message_block'' and public.dispatch_uuid_of(split_part(split_part(l.id,''#'',1),''/'',2)) = ($1->>''id'')::uuid)'),
		('messages', 'graph_tuples', array['from_source_rule_project'], '(l.from_kind=''message'' and public.dispatch_uuid_of(l.from_id) = ($1->>''id'')::uuid) or (l.from_kind=''message_block'' and public.dispatch_uuid_of(split_part(split_part(l.from_id,''#'',1),''/'',2)) = ($1->>''id'')::uuid)'),
		('messages', 'graph_tuples', array['to_source_rule_project'], '(l.to_kind=''message'' and public.dispatch_uuid_of(l.to_id) = ($1->>''id'')::uuid) or (l.to_kind=''message_block'' and public.dispatch_uuid_of(split_part(split_part(l.to_id,''#'',1),''/'',2)) = ($1->>''id'')::uuid)'),
		('check_results', 'check_result_retractions', array['rule_project'], 'l.result_id = ($1->>''id'')::uuid'),
		('check_results', 'graph_nodes', array['rule_project', 'check_rule_project'], 'l.kind=''result'' and public.dispatch_uuid_of(l.id) = ($1->>''id'')::uuid'),
		('check_results', 'graph_tuples', array['from_rule_project', 'from_check_rule_project'], 'l.from_kind=''result'' and public.dispatch_uuid_of(l.from_id) = ($1->>''id'')::uuid'),
		('check_results', 'graph_tuples', array['to_rule_project', 'to_check_rule_project'], 'l.to_kind=''result'' and public.dispatch_uuid_of(l.to_id) = ($1->>''id'')::uuid'),
		('check_results', 'refs', array['to_rule_project', 'to_check_rule_project'], 'l.to_kind=''result'' and public.dispatch_uuid_of(l.to_id) = ($1->>''id'')::uuid'),
		('workflow_nodes', 'workflow_tuples', array['from_rule_project'], 'l.from_kind=($1->>''kind'') and l.from_id=($1->>''id'')'),
		('workflow_tuples', 'workflow_nodes', array['rule_project'], '($1->>''kind'')=''part_of'' and ($1->>''to_kind'')=''issue'' and l.kind=($1->>''from_kind'') and l.id=($1->>''from_id'')')
	) v(source_table, table_name, copies, predicate)
	)
	select e.source_table,e.table_name,e.copies || case
		when e.table_name in ('graph_tuples','refs') and 'from_rule_project'=any(e.copies) and not 'from_source_rule_project'=any(e.copies) then array['from_source_rule_project']
		when e.table_name in ('graph_tuples','refs') and 'to_rule_project'=any(e.copies) and not 'to_source_rule_project'=any(e.copies) then array['to_source_rule_project']
		when 'source_rule_project'=any(public.dispatch_rule_project_columns(e.table_name)) and not 'source_rule_project'=any(e.copies) then array['source_rule_project']
		else '{}'::text[] end,e.predicate from edges e;
end;

create function public.dispatch_rule_project_cascade_plan(source_table text)
returns table (depth integer, table_name text, copies text[], predicate text)
language sql immutable security invoker set search_path = pg_catalog, public
begin atomic
	with recursive paths(table_name, copies, predicate, visited) as (
		select e.table_name, e.copies, e.predicate, array[e.source_table, e.table_name]
		from public.dispatch_rule_project_edges() e where e.source_table = $1
		union all
		select e.table_name, e.copies,
			format('exists (select from public.%I p%s where (%s) and (%s))', p.table_name, cardinality(p.visited),
				replace(p.predicate, 'l.', 'p' || cardinality(p.visited)::text || '.'),
				replace(e.predicate, '$1', 'to_jsonb(p' || cardinality(p.visited)::text || ')')),
			p.visited || e.table_name
		from paths p join public.dispatch_rule_project_edges() e on e.source_table=p.table_name
		where not e.table_name = any(p.visited[2:cardinality(p.visited)])
	)
	select min(cardinality(p.visited))::integer, p.table_name, p.copies, p.predicate
	from paths p
	group by p.table_name, p.copies, p.predicate;
end;

create function public.dispatch_rule_project_repair(source_table text, source_row jsonb, operation text) returns void
language plpgsql volatile security invoker set search_path = pg_catalog, public
as $$
declare
	plan record;
	held record;
	copy record;
	keys text[];
	ordering text;
	lock_mode text;
	row_lock text;
	copy_source boolean;
	filter text;
	empty_filter text;
	computed text;
	sets text;
	values_row jsonb;
	changed boolean;
	marked boolean;
	key text;
begin
	for plan in select * from public.dispatch_rule_project_cascade_plan(source_table) order by depth, table_name, copies, predicate loop
		select p.keys,p.copy_source into keys,copy_source from public.dispatch_rule_project_keys(plan.table_name) p;
		select string_agg(case when plan.table_name='graph_nodes' then format('l.%I collate "C"', k)
			else format('l.%I', k) end, ', ') into ordering from unnest(keys) k;
		if plan.table_name='doc_ask_block_authors' then
			ordering := 'l.artifact_id,public.block_id_key(l.block_id)';
		end if;
		filter := case when operation = 'truncate' then 'true' else plan.predicate end;
		select string_agg(format('l.%I is null', c), ' or ') into empty_filter from unnest(plan.copies) c;
		lock_mode := case when operation = 'insert' and source_table <> 'workflow_tuples' then ' skip locked' else '' end;
		if lock_mode <> '' then filter := '(' || filter || ') and (' || empty_filter || ')'; end if;
		row_lock := case when copy_source or (source_table='document_blocks' and plan.table_name='refs') then 'for update' else 'for no key update' end;
		for held in execute format('select to_jsonb(l) as row_value, l.ctid as location from public.%I l where %s order by %s, l.ctid %s of l%s', plan.table_name, filter, ordering, row_lock, lock_mode) using source_row loop
			computed := '';
			sets := '';
			for copy in select * from public.dispatch_rule_project_copy_plan(plan.table_name) c where c.copy_name = any(plan.copies) loop
				if operation = 'insert' and source_table <> 'workflow_tuples' and held.row_value ->> copy.copy_name is not null then continue; end if;
				if operation = 'block_second' and held.row_value ->> copy.copy_name is null then continue; end if;
				computed := computed || case when computed='' then '' else ',' end || format('%L, %s', copy.copy_name, copy.expression);
				sets := sets || case when sets='' then '' else ',' end || format('%I = ($2->>%L)', copy.copy_name, copy.copy_name);
			end loop;
			if computed = '' then continue; end if;
			execute format('select jsonb_build_object(%s) from jsonb_populate_record(null::public.%I, $1) l', computed, plan.table_name)
				into values_row using held.row_value;
			select exists (select from jsonb_each(values_row) v where held.row_value -> v.key is distinct from v.value) into changed;
			if not changed then continue; end if;
			marked := plan.table_name in ('artifacts', 'asks', 'comments', 'messages', 'check_results', 'events',
				'comment_mentions', 'comment_deliveries', 'delivery_pull_requests', 'document_edit_notices',
				'document_search', 'pull_request_heads', 'pull_request_texts', 'search_coverage_issues',
				'workflow_nodes', 'workflow_tuples');
			if marked then
				key := public.dispatch_rule_project_row_key(held.row_value, keys);
				insert into public.rule_project_own_updates(xact, table_name, row_key)
				values (pg_current_xact_id(), plan.table_name, key);
			end if;
			execute format('update public.%I set %s where ctid=$1', plan.table_name, sets) using held.location, values_row;
		end loop;
	end loop;
end $$;

create function public.dispatch_rule_project_source() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public
as $$
declare
	r record;
begin
	if not public.dispatch_rule_project_writing() then return null; end if;
	if tg_op = 'UPDATE' and exists (select from public.rule_project_fill f where f.filling_xact=pg_current_xact_id()) then return null; end if;
	-- The initiating repair walks descendants with its original mode. Reentering through a parent
	-- copy would turn an insert's nonblocking fill into a change cascade that waits.
	if tg_op = 'UPDATE' and pg_trigger_depth()>1
		and public.dispatch_rule_project_own_copy_update(tg_table_name,to_jsonb(old),to_jsonb(new)) then
		return null;
	end if;
	if tg_op = 'INSERT' then
		for r in select to_jsonb(n) as value from rule_project_new_rows n loop
			perform public.dispatch_rule_project_repair(tg_table_name, r.value, 'insert');
			if tg_table_name = 'document_blocks' and exists (select from public.document_blocks b
				where b.node_id=r.value->>'node_id' and b.artifact_id<>(r.value->>'artifact_id')::uuid) then
				perform public.dispatch_rule_project_repair(tg_table_name, r.value, 'block_second');
			end if;
		end loop;
	elsif tg_op = 'DELETE' then
		for r in select to_jsonb(o) as value from rule_project_old_rows o loop
			perform public.dispatch_rule_project_repair(tg_table_name, r.value, 'delete');
		end loop;
	elsif tg_op = 'UPDATE' then
		perform public.dispatch_rule_project_repair(tg_table_name, to_jsonb(old), 'change');
		perform public.dispatch_rule_project_repair(tg_table_name, to_jsonb(new), 'change');
	else
		perform public.dispatch_rule_project_repair(tg_table_name, null, 'truncate');
	end if;
	return null;
end $$;

create function public.dispatch_rule_project_install_sources() returns void
language plpgsql set search_path = pg_catalog, public
as $install$
declare
	s record;
	base_columns text[];
	copy_columns text[];
	columns text;
	changed text;
	base_changed text;
begin
	for s in select * from (values
		('issues', array['key', 'project_key']),
		('artifacts', array['id', 'issue_key', 'project_key', 'session_id', 'slug', 'ref_key']),
		('asks', array['id', 'issue_key', 'artifact_id']),
		('comments', array['id', 'issue_key', 'artifact_id']),
		('messages', array['id', 'issue_key', 'source_project']),
		('check_results', array['id', 'issue_key', 'check_issue_key']),
		('events', array['id', 'project_key', 'issue_key', 'artifact_id', 'type', 'payload']),
		('going_requests', array['id', 'project']),
		('document_blocks', array['artifact_id', 'block_id', 'node_id']),
		('pull_request_heads', array['repo', 'number', 'issue_key']),
		('workflow_nodes', array['kind', 'id', 'attributes']),
		('workflow_tuples', array['seq', 'from_kind', 'from_id', 'kind', 'to_kind', 'to_id'])
	) v(name, columns) loop
		base_columns := s.columns;
		copy_columns := case when s.name in ('artifacts', 'asks', 'comments', 'messages', 'check_results', 'events', 'pull_request_heads', 'workflow_nodes') then array['rule_project'] else '{}'::text[] end;
		if s.name='events' then copy_columns := array_append(copy_columns, 'source_rule_project'); end if;
		select string_agg(quote_ident(c), ', '), string_agg(format('old.%I is distinct from new.%I', c, c), ' or ')
			into columns, changed from unnest(base_columns || copy_columns) c;
		select string_agg(format('old.%I is distinct from new.%I', c, c), ' or ') into base_changed from unnest(base_columns) c;
		execute format('create trigger z_rule_project_lock before update of %s on public.%I for each row when (%s) execute function public.dispatch_rule_project_lock_source()', columns, s.name, changed);
		execute format('create trigger rule_project_source_insert after insert on public.%I referencing new table as rule_project_new_rows for each statement execute function public.dispatch_rule_project_source()', s.name);
		execute format('create trigger rule_project_source_delete after delete on public.%I referencing old table as rule_project_old_rows for each statement execute function public.dispatch_rule_project_source()', s.name);
		execute format('create trigger rule_project_source_update after update of %s on public.%I for each row when (%s) execute function public.dispatch_rule_project_source()', columns, s.name, changed);
		execute format('create trigger rule_project_source_truncate after truncate on public.%I for each statement execute function public.dispatch_rule_project_source()', s.name);
		if s.name not in ('workflow_nodes', 'workflow_tuples') then
			execute format('create trigger a0_rule_project_refuse_update before update of %s on public.%I for each row when (%s) execute function public.dispatch_rule_project_refuse_isolation()', (select string_agg(quote_ident(c), ', ') from unnest(base_columns) c), s.name, base_changed);
			execute format('create trigger a0_rule_project_refuse_delete before delete on public.%I for each row execute function public.dispatch_rule_project_refuse_isolation()', s.name);
		end if;
		execute format('create trigger a0_rule_project_refuse_truncate before truncate on public.%I for each statement execute function public.dispatch_rule_project_refuse_isolation()', s.name);
	end loop;
end $install$;

select public.dispatch_rule_project_install_sources();
drop function public.dispatch_rule_project_install_sources();

create trigger a0_rule_project_refuse_insert before insert on public.document_blocks
	for each row execute function public.dispatch_rule_project_refuse_isolation();

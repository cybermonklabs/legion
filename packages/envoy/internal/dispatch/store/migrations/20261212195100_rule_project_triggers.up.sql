set local lock_timeout = '500ms';

lock table public.artifact_retirements, public.artifact_reviews, public.artifact_versions, public.artifacts,
	public.ask_block_refs, public.ask_block_state, public.ask_block_texts, public.ask_blocks, public.ask_followers,
	public.ask_rewrites, public.asks, public.block_refs, public.check_result_retractions, public.check_results,
	public.comment_block_refs, public.comment_block_state, public.comment_block_texts, public.comment_blocks,
	public.comment_deliveries, public.comment_fallback_copies, public.comment_mentions, public.comment_thread_follows,
	public.comment_watermarks, public.comments, public.decision_keeps, public.definitions, public.delivery_pull_requests,
	public.design_gates, public.doc_ask_block_authors, public.doc_checkpoints, public.doc_closed_edit_sources,
	public.doc_conditional_edit_queue, public.doc_pending_authors, public.doc_retired_clients, public.doc_snapshots,
	public.doc_updates, public.document_block_texts, public.document_block_versions, public.document_blocks,
	public.document_edit_notices, public.document_indexed_versions, public.document_search, public.embedding_issue_sources,
	public.embedding_window_states, public.event_write_ids, public.events, public.going_events, public.going_request_posts,
	public.graph_nodes, public.graph_tuples, public.handoffs, public.issue_components, public.issue_external_links,
	public.issue_links, public.issue_role_holders, public.issue_role_session_holders, public.issue_sessions,
	public.kept_delivery_expiries, public.message_block_refs, public.message_block_state, public.message_blocks,
	public.message_deliveries, public.message_send_request_keys, public.messages, public.outbox_role_copy_expiries,
	public.outbox_role_undelivered_notes, public.post_body_history, public.priority_tuples, public.project_access_changes,
	public.pull_request_attribution_moves, public.pull_request_heads, public.pull_request_reads_owed, public.pull_request_texts,
	public.question_document_revisions, public.question_owner_revisions, public.question_version_revisions,
	public.reference_excerpt_freshness, public.reference_excerpt_owed, public.refs, public.search_coverage_issues,
	public.search_term_queue, public.search_text_versions_spec, public.user_agent_thread_dismissed, public.user_ask_snooze,
	public.user_document_reads, public.user_issue_state, public.workflow_nodes, public.workflow_tuples, public.write_suggestions
	in share row exclusive mode;

create function public.dispatch_rule_project_copy_plan(table_name text)
returns table (copy_name text, expression text, lookup_keys text[])
language sql immutable security invoker set search_path = pg_catalog, public
begin atomic
	with copies(copy_name, expression, lookup_keys) as (
	select 'rule_project', 'public.dispatch_rule_project_of_issue(l.' || v.key || ')', array[v.key]
	from (values
		('check_results', 'issue_key'), ('design_gates', 'issue'), ('embedding_issue_sources', 'key'),
		('handoffs', 'issue_key'), ('issue_components', 'issue_key'), ('issue_external_links', 'issue_key'),
		('issue_role_holders', 'issue_key'), ('issue_role_session_holders', 'issue_key'), ('issue_sessions', 'issue_key'),
		('search_coverage_issues', 'key'), ('search_text_versions_spec', 'id'), ('user_issue_state', 'issue_key'),
		('messages', 'issue_key'), ('delivery_pull_requests', 'issue_key'), ('pull_request_heads', 'issue_key')
	) v(name, key) where v.name = $1
	union all
	select 'rule_project', 'public.dispatch_rule_project_of_document(l.artifact_id)', array['artifact_id']
	where $1 in ('artifact_reviews', 'artifact_versions', 'artifact_retirements', 'block_refs', 'decision_keeps',
		'doc_ask_block_authors', 'doc_checkpoints', 'doc_closed_edit_sources', 'doc_conditional_edit_queue',
		'doc_pending_authors', 'doc_retired_clients', 'doc_snapshots', 'doc_updates', 'document_block_texts',
		'document_block_versions', 'document_blocks', 'document_edit_notices', 'document_indexed_versions',
		'document_search', 'question_document_revisions', 'question_version_revisions',
		'reference_excerpt_freshness', 'reference_excerpt_owed', 'user_document_reads')
	union all
	select 'rule_project', 'public.dispatch_rule_project_of_issue_or_document(l.issue_key, l.artifact_id)', array['issue_key', 'artifact_id']
	where $1 in ('asks', 'comments', 'comment_watermarks', 'question_owner_revisions')
	union all
	select 'rule_project', 'public.dispatch_rule_project_of_ask(l.ask_id)', array['ask_id']
	where $1 in ('ask_block_refs', 'ask_block_state', 'ask_block_texts', 'ask_blocks', 'ask_followers', 'ask_rewrites', 'user_ask_snooze')
	union all
	select 'rule_project', 'public.dispatch_rule_project_of_comment(l.comment_id)', array['comment_id']
	where $1 in ('comment_block_refs', 'comment_block_state', 'comment_block_texts', 'comment_blocks',
		'comment_deliveries', 'comment_fallback_copies', 'comment_mentions', 'comment_thread_follows')
	union all
	select 'rule_project', 'public.dispatch_rule_project_of_message(l.message_id)', array['message_id']
	where $1 in ('message_block_refs', 'message_block_state', 'message_blocks', 'message_deliveries',
		'message_send_request_keys', 'user_agent_thread_dismissed')
	union all
	select 'rule_project', 'public.dispatch_rule_project_of_event(l.event_id)', array['event_id']
	where $1 in ('event_write_ids', 'outbox_role_copy_expiries', 'outbox_role_undelivered_notes', 'project_access_changes')
	union all
	select 'rule_project', 'public.dispatch_rule_project_of_going_request(l.request_id)', array['request_id']
	where $1 in ('going_events', 'going_request_posts')
	union all
	select 'rule_project', 'public.dispatch_rule_project_of_pull_request(l.repo, l.number)', array['repo', 'number']
	where $1 in ('pull_request_reads_owed', 'pull_request_texts')
	union all
	select v.copy_name, v.expression, v.lookup_keys from (values
		('artifacts', 'rule_project', 'public.dispatch_rule_project_of_artifact(l.issue_key, l.project_key)', array['issue_key', 'project_key']),
		('definitions', 'rule_project', 'case when l.ask_id is not null then public.dispatch_rule_project_of_ask(l.ask_id) else public.dispatch_rule_project_of_document(l.artifact_id) end', array['ask_id', 'artifact_id']),
		('kept_delivery_expiries', 'rule_project', 'case when l.post_kind = ''comment'' then public.dispatch_rule_project_of_comment(l.post_id) else public.dispatch_rule_project_of_message(l.post_id) end', array['post_kind', 'post_id']),
		('post_body_history', 'rule_project', 'case when l.comment_id is not null then public.dispatch_rule_project_of_comment(l.comment_id) else public.dispatch_rule_project_of_message(l.message_id) end', array['comment_id', 'message_id']),
		('check_result_retractions', 'rule_project', 'public.dispatch_rule_project_of_check_result(l.result_id)', array['result_id']),
		('events', 'rule_project', 'public.dispatch_rule_project_of_event_row(l.project_key, l.issue_key, l.artifact_id, l.type, l.payload)', array['project_key', 'issue_key', 'artifact_id', 'type', 'payload']),
		('embedding_window_states', 'rule_project', 'public.dispatch_rule_project_of_embedding_window(l.kind, l.owner_key)', array['kind', 'owner_key']),
		('issue_links', 'rule_project', 'public.dispatch_rule_project_of_issue(l.issue_key)', array['issue_key']),
		('issue_links', 'target_rule_project', 'public.dispatch_rule_project_of_issue(l.target_key)', array['target_key']),
		('graph_nodes', 'rule_project', 'case when l.kind = ''result'' then public.dispatch_rule_project_of_check_result(public.dispatch_uuid_of(l.id)) when l.kind in (''ask_block'',''comment_block'',''message_block'') then public.dispatch_rule_project_of_node(l.kind,l.id) end', array['kind', 'id']),
		('graph_nodes', 'check_rule_project', 'public.dispatch_rule_project_of_node_check(l.kind, l.id)', array['kind', 'id']),
		('graph_nodes', 'source_rule_project', 'case when l.kind = ''message'' and l.project_key is null and l.parties is not null then public.dispatch_rule_project_of_message_source(public.dispatch_uuid_of(l.id)) when l.kind = ''message_block'' then public.dispatch_rule_project_of_node_source(l.kind,l.id) end', array['kind', 'id', 'project_key', 'parties']),
		('graph_tuples', 'from_rule_project', 'public.dispatch_rule_project_of_node(l.from_kind, l.from_id)', array['from_kind', 'from_id']),
		('graph_tuples', 'to_rule_project', 'public.dispatch_rule_project_of_node(l.to_kind, l.to_id)', array['to_kind', 'to_id']),
		('graph_tuples', 'from_check_rule_project', 'public.dispatch_rule_project_of_node_check(l.from_kind, l.from_id)', array['from_kind', 'from_id']),
		('graph_tuples', 'to_check_rule_project', 'public.dispatch_rule_project_of_node_check(l.to_kind, l.to_id)', array['to_kind', 'to_id']),
		('refs', 'from_rule_project', 'public.dispatch_rule_project_of_ref_end(true, l.from_kind, l.from_id)', array['from_kind', 'from_id']),
		('refs', 'to_rule_project', 'public.dispatch_rule_project_of_ref_end(false, l.to_kind, l.to_id)', array['to_kind', 'to_id']),
		('refs', 'to_check_rule_project', 'public.dispatch_rule_project_of_node_check(l.to_kind, l.to_id)', array['to_kind', 'to_id']),
		('workflow_nodes', 'rule_project', 'public.dispatch_rule_project_of_workflow_node(l.kind, l.id, l.attributes)', array['kind', 'id', 'attributes']),
		('priority_nodes', 'rule_project', 'null::text', array['kind', 'id']),
		('workflow_tuples', 'from_rule_project', 'public.dispatch_rule_project_of_workflow_tuple(l.from_kind, l.from_id)', array['from_kind', 'from_id']),
		('workflow_tuples', 'to_rule_project', 'null::text', array['to_kind', 'to_id']),
		('priority_tuples', 'from_rule_project', 'case when l.from_kind = ''issue'' then public.dispatch_rule_project_of_issue(l.from_id) end', array['from_kind', 'from_id']),
		('priority_tuples', 'to_rule_project', 'case when l.to_kind = ''issue'' then public.dispatch_rule_project_of_issue(l.to_id) end', array['to_kind', 'to_id']),
		('pull_request_attribution_moves', 'from_rule_project', 'public.dispatch_rule_project_of_issue(l.from_key)', array['from_key']),
		('pull_request_attribution_moves', 'to_rule_project', 'public.dispatch_rule_project_of_issue(l.to_key)', array['to_key']),
		('search_term_queue', 'rule_project', 'case when l.issue_key is not null then public.dispatch_rule_project_of_issue(l.issue_key) when l.artifact_id is not null then public.dispatch_rule_project_of_document(l.artifact_id) when l.kind = ''message'' then public.dispatch_rule_project_of_message(l.item_id) end', array['issue_key', 'artifact_id', 'kind', 'item_id']),
		('write_suggestions', 'rule_project', 'case when l.source_ask_id is not null then public.dispatch_rule_project_of_ask(l.source_ask_id) when l.source_issue_key is not null then public.dispatch_rule_project_of_issue(l.source_issue_key) else public.dispatch_rule_project_of_document(l.source_artifact_id) end', array['source_ask_id', 'source_issue_key', 'source_artifact_id'])
	) v(name, copy_name, expression, lookup_keys) where v.name = $1
	)
	select * from copies
	union all
	select 'source_rule_project', 'public.dispatch_rule_project_of_message_party(l.message_id)', array['message_id']
	where $1 in ('message_block_refs','message_block_state','message_blocks','message_deliveries','message_send_request_keys','user_agent_thread_dismissed')
	union all
	select 'source_rule_project', 'public.dispatch_rule_project_of_event_source(l.event_id)', array['event_id']
	where $1 in ('event_write_ids','outbox_role_copy_expiries','outbox_role_undelivered_notes','project_access_changes')
	union all
	select v.copy_name,v.expression,v.lookup_keys from (values
		('events','source_rule_project','public.dispatch_rule_project_of_event_source_row(l.project_key,l.issue_key,l.artifact_id,l.type,l.payload)',array['project_key','issue_key','artifact_id','type','payload']),
		('post_body_history','source_rule_project','case when l.comment_id is null then public.dispatch_rule_project_of_message_party(l.message_id) end',array['comment_id','message_id']),
		('kept_delivery_expiries','source_rule_project','case when l.post_kind=''message'' then public.dispatch_rule_project_of_message_party(l.post_id) end',array['post_kind','post_id']),
		('embedding_window_states','source_rule_project','public.dispatch_rule_project_of_window_source(l.kind,l.owner_key)',array['kind','owner_key']),
		('search_term_queue','source_rule_project','case when l.issue_key is null and l.artifact_id is null and l.kind=''message'' then public.dispatch_rule_project_of_message_party(l.item_id) end',array['issue_key','artifact_id','kind','item_id']),
		('refs','from_source_rule_project','public.dispatch_rule_project_of_ref_source(true,l.from_kind,l.from_id)',array['from_kind','from_id']),
		('refs','to_source_rule_project','public.dispatch_rule_project_of_ref_source(false,l.to_kind,l.to_id)',array['to_kind','to_id']),
		('graph_tuples','from_source_rule_project','public.dispatch_rule_project_of_node_source(l.from_kind,l.from_id)',array['from_kind','from_id']),
		('graph_tuples','to_source_rule_project','public.dispatch_rule_project_of_node_source(l.to_kind,l.to_id)',array['to_kind','to_id'])
	) v(name,copy_name,expression,lookup_keys) where v.name=$1;
end;

create function public.dispatch_rule_project_row_key(row_value jsonb, keys text[]) returns text
language sql immutable security invoker set search_path = pg_catalog, public
return (select coalesce(jsonb_agg($1 -> k order by n), '[]'::jsonb)::text from unnest($2) with ordinality v(k, n));

create function public.dispatch_rule_project_own_copy_update(table_name text, old_row jsonb, new_row jsonb, ignored text[] default '{}') returns boolean
language plpgsql stable security definer set search_path = pg_catalog, public
as $$
declare
	copies text[] := public.dispatch_rule_project_columns(table_name);
	xid xid8 := pg_current_xact_id_if_assigned();
	marker_key text;
begin
	if xid is null
		or old_row - copies - ignored is distinct from new_row - copies - ignored
		or not exists (select from unnest(copies) c where old_row -> c is distinct from new_row -> c) then
		return false;
	end if;
	if exists (select from public.rule_project_fill f where f.filling_xact = xid) then return true; end if;
	select public.dispatch_rule_project_row_key(new_row, p.keys) into marker_key
	from public.dispatch_rule_project_keys(table_name) p;
	return exists (select from public.rule_project_own_updates m
		where m.xact = xid and m.table_name = $1 and m.row_key = marker_key);
end $$;

create function public.dispatch_rule_project_lock_source() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public
as $$
begin
	if not public.dispatch_rule_project_writing() then return new; end if;
	execute format('select from public.%I where ctid = $1 for update', tg_table_name) using old.ctid;
	return new;
end $$;

create function public.dispatch_rule_project_refuse_isolation() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public
as $$
begin
	if not public.dispatch_rule_project_writing() then
		if tg_op = 'TRUNCATE' then return null; elsif tg_op = 'DELETE' then return old; else return new; end if;
	end if;
	if current_setting('transaction_isolation') <> 'read committed' then
		raise exception 'dispatch: source changes require read committed while copied projects act' using errcode = '40001';
	end if;
	if tg_op = 'TRUNCATE' then return null; elsif tg_op = 'DELETE' then return old; else return new; end if;
end $$;

create function public.graph_nodes_refuse_project_move() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public
as $$
begin
	if not public.dispatch_rule_project_writing() then
		if tg_op = 'DELETE' then return old; else return new; end if;
	end if;
	if tg_op = 'UPDATE' then
		if (old.kind, old.id, old.project_key) is not distinct from (new.kind, new.id, new.project_key) then return new; end if;
	end if;
	raise exception 'dispatch: a graph node with a project cannot be removed, moved or renamed while copied projects act' using errcode = '0A000';
end $$;

create function public.graph_nodes_refuse_truncate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public
as $$
begin
	if public.dispatch_rule_project_writing() then
		raise exception 'dispatch: graph nodes cannot be truncated while copied projects act' using errcode = '0A000';
	end if;
	return null;
end $$;

create function public.dispatch_rule_project_workflow() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public
as $$
declare
	before_row jsonb;
	after_row jsonb;
	identity record;
begin
	if not public.dispatch_rule_project_writing() then
		if tg_op = 'DELETE' then return old; else return new; end if;
	end if;
	if tg_op = 'UPDATE' and public.dispatch_rule_project_own_copy_update(tg_table_name, to_jsonb(old), to_jsonb(new)) then return new; end if;
	if tg_table_name = 'workflow_tuples' then
		if tg_op <> 'INSERT' then before_row := to_jsonb(old); end if;
		if tg_op <> 'DELETE' then after_row := to_jsonb(new); end if;
		if coalesce(before_row ->> 'kind', '') <> 'part_of' and coalesce(after_row ->> 'kind', '') <> 'part_of' then
			if tg_op = 'DELETE' then return old; else return new; end if;
		end if;
	end if;
	if current_setting('transaction_isolation') <> 'read committed' then
		raise exception 'dispatch: workflow writes require read committed while copied projects act' using errcode = '40001';
	end if;
	if tg_table_name = 'workflow_nodes' then
		if tg_op = 'INSERT' then perform pg_advisory_xact_lock(hashtextextended('rule_project workflow node ' || new.kind || '/' || new.id, 0)); end if;
	else
		for identity in select distinct r ->> 'from_kind' as kind, r ->> 'from_id' as id
			from (values (before_row), (after_row)) v(r) where r ->> 'kind' = 'part_of' order by 1, 2 loop
			perform pg_advisory_xact_lock(hashtextextended('rule_project workflow node ' || identity.kind || '/' || identity.id, 0));
		end loop;
	end if;
	if tg_op = 'DELETE' then return old; else return new; end if;
end $$;

create function public.pull_request_texts_rule_project_keep() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public
as $$
begin
	if not public.dispatch_rule_project_writing() then return new; end if;
	if public.dispatch_rule_project_own_copy_update(tg_table_name, to_jsonb(old), to_jsonb(new),
		array['title_keys', 'cited_issues', 'branch_keys', 'commit_keys', 'body_trailer_keys', 'commit_trailer_keys', 'reading']) then
		new.title_keys := old.title_keys;
		new.cited_issues := old.cited_issues;
		new.branch_keys := old.branch_keys;
		new.commit_keys := old.commit_keys;
		new.body_trailer_keys := old.body_trailer_keys;
		new.commit_trailer_keys := old.commit_trailer_keys;
		new.reading := old.reading;
	end if;
	return new;
end $$;

create function public.dispatch_rule_project_install_children() returns void
language plpgsql set search_path = pg_catalog, public
as $install$
declare
	t record;
	c record;
	walk_keys text[];
	columns text;
	body text;
	changed text;
	key_changed text;
	lookup text;
	copy_source boolean;
	keys_sql text := '';
begin
	for t in select distinct relation.relname from pg_class relation join pg_namespace n on n.oid = relation.relnamespace
		where n.nspname = 'public' and cardinality(public.dispatch_rule_project_columns(relation.relname)) > 0
		and relation.relname not in ('dashboard_builds', 'server_processes', 'priority_nodes') order by relation.relname loop
		select array_agg(a.attname::text order by k.n) into walk_keys
		from pg_index i cross join lateral unnest(i.indkey) with ordinality k(attnum, n)
		join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
		where i.indrelid = format('public.%I', t.relname)::regclass and i.indisprimary;
		if walk_keys is null then
			walk_keys := case t.relname when 'comment_watermarks' then array['issue_key', 'artifact_id']
				when 'doc_ask_block_authors' then array['artifact_id', 'block_id']
				when 'going_events' then array['request_id', 'sequence']
				when 'going_request_posts' then array['request_id']
				when 'question_document_revisions' then array['artifact_id', 'xid']
				when 'question_owner_revisions' then array['issue_key', 'artifact_id', 'xid']
				when 'question_version_revisions' then array['artifact_id', 'number', 'xid'] end;
		end if;
		if walk_keys is null then raise exception 'no copied-project walk for %', t.relname; end if;
		select exists (
			select from pg_depend d join pg_proc p on p.oid=d.objid
			join pg_attribute a on a.attrelid=d.refobjid and a.attnum=d.refobjsubid
			where d.classid='pg_proc'::regclass and d.refclassid='pg_class'::regclass
				and d.refobjid=format('public.%I',t.relname)::regclass
				and p.pronamespace='public'::regnamespace and p.proname like 'dispatch\_rule\_project\_of\_%'
				and a.attname=any(public.dispatch_rule_project_columns(t.relname))
		) into copy_source;
		keys_sql := keys_sql || case when keys_sql = '' then '' else ',' end || format('(%L, %L::text[], %L::boolean)', t.relname, walk_keys, copy_source);
		select string_agg(distinct quote_ident(k), ', ' order by quote_ident(k)) into columns
		from (select unnest(lookup_keys) k from public.dispatch_rule_project_copy_plan(t.relname)
			union select unnest(walk_keys) union select unnest(public.dispatch_rule_project_columns(t.relname))) v;
		body := 'declare acting boolean;' || case when t.relname='graph_tuples'
			then ' incoming_copy_difference boolean := false; base_unchanged boolean := false;' else '' end ||
			' begin acting := public.dispatch_rule_project_writing();';
		if t.relname='graph_tuples' then
			select string_agg(format('new.%I is distinct from old.%I',copy_name,copy_name),' or ')
				into changed from public.dispatch_rule_project_copy_plan(t.relname);
			body := body || format(' if tg_op=''UPDATE'' and acting and (pg_trigger_depth()>1 or current_setting(''role'')<>''dispatch_app'') then incoming_copy_difference := %s; if incoming_copy_difference then base_unchanged := (to_jsonb(new)-public.dispatch_rule_project_columns(tg_table_name)) is not distinct from (to_jsonb(old)-public.dispatch_rule_project_columns(tg_table_name)); end if; end if;',changed);
		end if;
		for c in select * from public.dispatch_rule_project_copy_plan(t.relname) loop
			select string_agg(format('new.%I is distinct from old.%I', k, k), ' or ') into key_changed from unnest(c.lookup_keys) k;
			if t.relname='graph_nodes' and c.copy_name='source_rule_project' then
				key_changed := '(new.kind,new.id) is distinct from (old.kind,old.id) or (new.kind=''message'' and (new.project_key,new.parties) is distinct from (old.project_key,old.parties))';
			end if;
			select string_agg(format('new.%I is distinct from old.%I', k, k), ' or ') into changed from unnest(walk_keys) k;
			if t.relname in ('going_request_posts', 'question_document_revisions', 'question_owner_revisions', 'question_version_revisions') then changed := 'true'; end if;
			lookup := replace(c.expression, 'l.', 'new.');
			body := body || format(' if tg_op = ''INSERT'' then if acting then new.%1$I := %2$s; else new.%1$I := null; end if; else if not acting then if %3$s then new.%1$I := null; else new.%1$I := old.%1$I; end if; elsif (%3$s) or (%4$s) or ((pg_trigger_depth() > 1 or current_setting(''role'') <> ''dispatch_app'') and new.%1$I is distinct from old.%1$I) then new.%1$I := %2$s; else new.%1$I := old.%1$I; end if; end if;', c.copy_name, lookup, coalesce(key_changed, 'false'), coalesce(changed, 'false'));
		end loop;
		if t.relname='graph_tuples' then
			body := body || ' if tg_op=''UPDATE'' and acting and (pg_trigger_depth()>1 or current_setting(''role'')<>''dispatch_app'') and incoming_copy_difference and base_unchanged and new is not distinct from old then return null; end if;';
		end if;
		body := body || ' return new; end';
		execute format('create function public.%I() returns trigger language plpgsql volatile security definer set search_path = pg_catalog, public as %L', t.relname || '_rule_project_copy', body);
		execute format('create trigger a_rule_project_copy before insert or update %s on public.%I for each row execute function public.%I()',
			case when t.relname in ('going_request_posts', 'question_document_revisions', 'question_owner_revisions', 'question_version_revisions') then '' else 'of ' || columns end,
			t.relname, t.relname || '_rule_project_copy');
	end loop;
	execute 'create function public.dispatch_rule_project_keys(table_name text) returns table(keys text[], copy_source boolean) language sql immutable security invoker set search_path = pg_catalog, public as ' ||
		quote_literal('select v.keys,v.copy_source from (values ' || keys_sql || ') v(name, keys, copy_source) where v.name = $1');
end $install$;

select public.dispatch_rule_project_install_children();
drop function public.dispatch_rule_project_install_children();

create trigger graph_nodes_refuse_project_move before delete or update of project_key, kind, id on public.graph_nodes
	for each row when (old.project_key is not null) execute function public.graph_nodes_refuse_project_move();
create trigger graph_nodes_refuse_truncate before truncate on public.graph_nodes
	for each statement execute function public.graph_nodes_refuse_truncate();
create trigger a0_rule_project_workflow before insert or update or delete on public.workflow_nodes
	for each row execute function public.dispatch_rule_project_workflow();
create trigger a0_rule_project_workflow before insert or update or delete on public.workflow_tuples
	for each row execute function public.dispatch_rule_project_workflow();
create trigger pull_request_texts_rule_project_keep before update on public.pull_request_texts
	for each row execute function public.pull_request_texts_rule_project_keep();

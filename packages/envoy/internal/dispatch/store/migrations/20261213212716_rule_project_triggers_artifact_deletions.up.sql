-- The earlier metadata functions can already exist on a database whose first fill completed.
-- Restate them here so the new table joins the same source cascade and bounded fill on upgrade.
set local lock_timeout = '500ms';
lock table public.artifact_deletions in share row exclusive mode;

-- An older pass can have cached its table plan before the registration migration. Its global
-- reading flag cannot authorize this table until its initial walk ended in the current generation.
create or replace function public.dispatch_rule_project_reading() returns boolean
language sql stable security definer
set search_path = pg_catalog, public
begin atomic
	select coalesce((select held.reading from public.rule_project_reading held where held.singleton), false)
		and exists (
			select from public.rule_project_fill fill
			join public.rule_project_earlier_mark mark on mark.singleton and mark.generation = fill.generation
			where fill.table_name = 'artifact_deletions'
				and (fill.pass > 0 or fill.done_at is not null));
end;

create or replace function public.dispatch_rule_project_columns(table_name text) returns text[]
language sql immutable parallel safe
return case
	when $1 = 'issue_links' then array['rule_project', 'target_rule_project']
	when $1 = 'graph_nodes' then array['rule_project', 'check_rule_project', 'source_rule_project']
	when $1 = 'graph_tuples' then array['from_rule_project', 'to_rule_project', 'from_check_rule_project', 'to_check_rule_project', 'from_source_rule_project', 'to_source_rule_project']
	when $1 = 'refs' then array['from_rule_project', 'to_rule_project', 'from_source_rule_project', 'to_source_rule_project', 'to_check_rule_project']
	when $1 = 'priority_members' then array['rule_projects']
	when $1 in ('message_block_refs', 'message_block_state', 'message_blocks', 'message_deliveries',
		'message_send_request_keys', 'user_agent_thread_dismissed', 'post_body_history', 'kept_delivery_expiries',
		'embedding_window_states', 'search_term_queue', 'events', 'event_write_ids',
		'outbox_role_copy_expiries', 'outbox_role_undelivered_notes', 'project_access_changes')
		then array['rule_project', 'source_rule_project']
	when $1 in ('priority_tuples', 'pull_request_attribution_moves', 'workflow_tuples')
		then array['from_rule_project', 'to_rule_project']
	when $1 in ('dashboard_builds', 'server_processes') then array['rule_project_writer']
	when $1 in ('artifact_deletions', 'artifact_retirements', 'artifact_reviews', 'artifact_versions', 'artifacts', 'ask_block_refs',
		'ask_block_state', 'ask_block_texts', 'ask_blocks', 'ask_followers', 'ask_rewrites', 'asks', 'block_refs',
		'check_result_retractions', 'check_results', 'comment_block_refs', 'comment_block_state',
		'comment_block_texts', 'comment_blocks', 'comment_deliveries', 'comment_fallback_copies',
		'comment_mentions', 'comment_thread_follows', 'comment_watermarks', 'comments', 'decision_keeps',
		'definitions', 'delivery_pull_requests', 'design_gates', 'doc_ask_block_authors', 'doc_checkpoints',
		'doc_closed_edit_sources', 'doc_conditional_edit_queue', 'doc_pending_authors', 'doc_retired_clients',
		'doc_snapshots', 'doc_updates', 'document_block_texts', 'document_block_versions', 'document_blocks',
		'document_edit_notices', 'document_indexed_versions', 'document_search', 'embedding_issue_sources',
		'going_events', 'going_request_posts', 'handoffs', 'issue_components', 'issue_external_links',
		'issue_role_holders', 'issue_role_session_holders', 'issue_sessions', 'messages', 'priority_nodes',
		'pull_request_heads', 'pull_request_reads_owed', 'pull_request_texts', 'question_document_revisions',
		'question_owner_revisions', 'question_version_revisions', 'reference_excerpt_freshness',
		'reference_excerpt_owed', 'search_coverage_issues', 'search_text_versions_spec', 'user_ask_snooze',
		'user_document_reads', 'user_issue_state', 'workflow_nodes', 'write_suggestions')
		then array['rule_project']
	else '{}'::text[]
end;

create or replace function public.dispatch_rule_project_copy_plan(table_name text)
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
	where $1 in ('artifact_deletions', 'artifact_reviews', 'artifact_versions', 'artifact_retirements', 'block_refs', 'decision_keeps',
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
		('graph_nodes', 'source_rule_project', 'public.dispatch_rule_project_of_node_source(l.kind,l.id)', array['kind', 'id']),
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

create or replace function public.dispatch_rule_project_edges()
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
	from unnest(array['artifact_deletions', 'artifact_reviews', 'artifact_versions', 'artifact_retirements', 'block_refs', 'decision_keeps',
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
		('comments', 'embedding_window_states', array['rule_project'], 'l.kind=''comment_part'' and public.dispatch_uuid_of(split_part(l.owner_key,''/'',2)) = ($1->>''id'')::uuid'),
		('comments', 'refs', array['from_rule_project'], 'l.from_kind=''comment'' and public.dispatch_uuid_of(l.from_id) = ($1->>''id'')::uuid'),
		('comments', 'refs', array['to_rule_project'], '(l.to_kind=''comment'' and public.dispatch_uuid_of(l.to_id) = ($1->>''id'')::uuid) or (l.to_kind=''comment_block'' and public.dispatch_uuid_of(split_part(split_part(l.to_id,''#'',1),''/'',2)) = ($1->>''id'')::uuid)'),
		('messages', 'kept_delivery_expiries', array['rule_project'], 'l.post_kind=''message'' and l.post_id = ($1->>''id'')::uuid'),
		('messages', 'embedding_window_states', array['rule_project'], 'l.kind=''message_part'' and public.dispatch_uuid_of(split_part(l.owner_key,''/'',2)) = ($1->>''id'')::uuid'),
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

-- Keep the literal key plan used by repairs; no cascade needs a catalog read for each row.
do $install$
declare
	t record;
	walk_keys text[];
	copy_source boolean;
	keys_sql text := '';
begin
	for t in select distinct relation.relname from pg_class relation join pg_namespace n on n.oid = relation.relnamespace
		where n.nspname = 'public' and cardinality(public.dispatch_rule_project_columns(relation.relname)) > 0
		and relation.relname not in ('dashboard_builds', 'server_processes', 'priority_nodes', 'priority_members') order by relation.relname loop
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
	end loop;
	execute 'create or replace function public.dispatch_rule_project_keys(table_name text) returns table(keys text[], copy_source boolean) language sql immutable security invoker set search_path = pg_catalog, public as ' ||
		quote_literal('select v.keys,v.copy_source from (values ' || keys_sql || ') v(name, keys, copy_source) where v.name = $1');
end $install$;

create function public.artifact_deletions_rule_project_copy() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public
as $$
declare
	acting boolean;
begin
	acting := public.dispatch_rule_project_writing();
	if tg_op = 'INSERT' then
		if acting then
			new.rule_project := public.dispatch_rule_project_of_document(new.artifact_id);
		else
			new.rule_project := null;
		end if;
	elsif not acting then
		if new.artifact_id is distinct from old.artifact_id then
			new.rule_project := null;
		else
			new.rule_project := old.rule_project;
		end if;
	elsif new.artifact_id is distinct from old.artifact_id
		or ((pg_trigger_depth() > 1 or current_setting('role') <> 'dispatch_app')
			and new.rule_project is distinct from old.rule_project) then
		new.rule_project := public.dispatch_rule_project_of_document(new.artifact_id);
	else
		new.rule_project := old.rule_project;
	end if;
	return new;
end $$;

create trigger a_rule_project_copy before insert or update of artifact_id, rule_project on public.artifact_deletions
	for each row execute function public.artifact_deletions_rule_project_copy();

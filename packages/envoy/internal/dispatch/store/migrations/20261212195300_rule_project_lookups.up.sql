-- 20261212195300_rule_project_lookups.up.sql — the lookups that read the project each row's rule
-- reads, the viewer's projects, and the switch's readers.
--
-- The lookups, dispatch_rule_project_of_<kind>, one for each parent a rule of R1's class reads
-- (P2). Each mirrors the branches of the #6138 rule function it stands beside, as the base holds it
-- after 20261203163628_row_security_keyed_lookups, and answers the project that function's
-- dispatch_sees_project call would get, or null where the rule calls no project rule (a party, a
-- session, a repository, an author) or the row is missing:
--
--   - issue: issues.project_key (dispatch_issue_visible);
--   - artifact: a document's own row, the issue's project where issue_key is set, else its own
--     project_key (dispatch_artifact_row_visible); document and document_by_ref_key: the document
--     by its id or its ref_key (dispatch_artifact_visible, dispatch_ref_visible's artifact end);
--   - issue_or_document (dispatch_issue_or_document_visible); ask, comment and message: the post by
--     its id (dispatch_ask_visible, dispatch_comment_visible, dispatch_message_id_visible);
--   - check_result (dispatch_check_result_visible); event_row and event: an event's owner, its own
--     project_key, else its issue's, else its document's (dispatch_event_row_visible,
--     dispatch_event_visible);
--   - going_request: the request's nonempty project string, independent of a projects row
--     (dispatch_going_request_id_visible);
--   - block_node: the one project of every document that holds a block at an address
--     (dispatch_ref_visible's block end); node: a graph tuple's end (dispatch_tuple_end_visible,
--     dispatch_node_visible); ref_end: a reference's end, from or to (dispatch_ref_visible);
--   - workflow_node: the issue a workflow node's attributes name, else its newest part_of tuple's
--     (dispatch_workflow_node_visible); workflow_tuple: the node a tuple starts from
--     (dispatch_workflow_tuple_visible);
--   - pull_request: the stored head of a pull request (dispatch_pull_request_visible);
--   - embedding_window: an embedding window's owner (dispatch_embedding_window_visible).
-- Separate source copies preserve the additional party/session restriction without making a
-- conversation project-owned. Result ends retain both their issue and their check's issue.
--
-- A lookup of a row whose parent is itself in the class reads the parent's copy, one hop, and
-- resolves the parent's rule itself where that copy is empty, coalesce(<copy>, <the parent's
-- lookup>), so a child written before the fill reaches its parent holds its project at once; it
-- reads the copy only while reading is on (dispatch_rule_project_reading), since a copy left stale
-- while writing was off is repaired only by the full pass that ends with reading on, and until then
-- it reads the base columns the rule reads. Every other read is of base columns.
--
-- Each lookup is language sql, volatile and security invoker, pins search_path, names every table
-- by its schema and has an SQL-standard body (begin atomic), so PostgreSQL records in pg_depend each
-- column it reads. It reads each row it uses in two steps: first, at every isolation level,
-- for key share of the row skip locked, which gives the answer and skips only a row another
-- transaction holds for update (a delete, a change of a key or of a column a copy follows, a lock
-- with no change), answering as for a missing row, an empty copy; then, above READ COMMITTED alone,
-- for share skip locked of the row the first step read, the lock and the read one statement, so the
-- project answered is the locked row's, and where that lock skips the row (an update of it in
-- flight, or a lock for no key update) dispatch_rule_project_refuse() answers 40001 at once; a
-- change committed after the snapshot is refused with PostgreSQL's own 40001. No lookup waits for a
-- row lock, and none asks for nowait. A row the lookup's own transaction holds is never skipped.
-- PostgreSQL refuses a locking clause in a stable function, on the nullable side of an outer join
-- and beside an aggregate, DISTINCT, GROUP BY or UNION, so each source is read in a locked select
-- of its own. workflow_node first reads the key of the newest part_of tuple with no lock, then
-- locks that exact tuple, and answers empty where it was skipped, never an older tuple's project.
-- block_node answers empty where its locked read finds fewer blocks at the address than a plain
-- count of them in the same statement, or where the documents that hold them hold no project or
-- two.
--
-- Invoker, because a lookup answers a project key, not a yes or no: run by dispatch_app it reads
-- under row security, so it answers nothing about a row the viewer cannot see. Only this change's
-- trigger functions, its fill and graphstore's owner-run copy repair call a lookup. No policy,
-- view or read-side function does.
--
-- dispatch_viewer_project_keys (P3) answers, as one text[], every key for which dispatch_sees_project
-- answers true for the viewer: the keys the viewer sees, and for an open viewer every public
-- project; dispatch_viewer_projects answers the same set while reading is on and null while it is
-- off, so each policy of this change takes #6138's rule then. A policy reads either as
-- (select …), an InitPlan, once for each scan.
--
-- The switch (P13): dispatch_rule_project_reading answers reading from rule_project_reading;
-- dispatch_rule_project_writing runs the protocol each Go path of this change follows before it
-- acts: a plain read of writing, which locks nothing, returning false where it is off; a try of the
-- gate shared (store.RuleProjectGateNamespace, store.RuleProjectGateKey), once in the transaction
-- and never waited for; then the mark's row read again, for key share at READ COMMITTED, which reads
-- its newest committed version, and for share above it, which PostgreSQL refuses with 40001 where an
-- arrival changed the row after the snapshot; it answers whether writing is on, and the first time
-- in a transaction it answers true it raises the notice `dispatch: rule project acting`, which
-- store.RetryDeadlock reads. dispatch_rule_project_refuse raises serialization_failure (40001).
--
-- A scoped graph-node insert must attempt an absent incoming key before locking any higher key.
-- Its interval hook runs as owner because dependent item blocks can be hidden from the writer;
-- it returns constant true so locking discloses no hidden identity, count or existence bit.
--
-- dispatch_rule_project_columns (section 7) lists each table's columns of this change, as literal
-- text, so its body names no relation: the copies of migration (1), and rule_project_writer of
-- migration (0b). The triggers, the fill and the tests read the list from it.
--
-- PostgreSQL takes ROW SHARE on each lookup source while analyzing its body at creation.
-- Lock those tables explicitly first so the migration's first-lock audit covers them.
-- Rollback is an image rollback: the release before calls none of them.

lock table public.artifacts, public.asks, public.check_results, public.comments, public.document_blocks,
	public.events, public.going_requests, public.graph_nodes, public.issues, public.messages, public.projects,
	public.pull_request_heads, public.workflow_nodes, public.workflow_tuples in row share mode;

create function public.dispatch_rule_project_refuse() returns text
language plpgsql volatile
as $$
begin
	raise exception 'dispatch: a row that a copied project is read from is held by a write in flight, or changed after this transaction''s snapshot; retry the transaction at read committed'
		using errcode = 'serialization_failure';
end $$;

create function public.dispatch_rule_project_reading() returns boolean
language sql stable security definer
set search_path = pg_catalog, public
begin atomic
	select coalesce((select held.reading from public.rule_project_reading held where held.singleton), false);
end;

create function public.dispatch_rule_project_writing() returns boolean
language plpgsql volatile security definer
set search_path = pg_catalog, public
as $$
declare
	writing boolean;
begin
	select mark.writing into writing from public.rule_project_earlier_mark mark where mark.singleton;
	if not coalesce(writing, false) then
		return false;
	end if;
	if coalesce(current_setting('dispatch.rule_project_gate', true), '') <> 'tried' then
		perform pg_catalog.pg_try_advisory_xact_lock_shared(1380995658, 0);
		perform pg_catalog.set_config('dispatch.rule_project_gate', 'tried', true);
	end if;
	if current_setting('transaction_isolation') = 'read committed' then
		select mark.writing into writing from public.rule_project_earlier_mark mark where mark.singleton for key share;
	else
		select mark.writing into writing from public.rule_project_earlier_mark mark where mark.singleton for share;
	end if;
	if not coalesce(writing, false) then
		return false;
	end if;
	if coalesce(current_setting('dispatch.rule_project_acting', true), '') <> 'on' then
		perform pg_catalog.set_config('dispatch.rule_project_acting', 'on', true);
		raise notice 'dispatch: rule project acting';
	end if;
	return true;
end $$;

create function public.dispatch_rule_project_lock_interval(
	candidate_kinds text[], candidate_ids text[], candidate_projects text[], candidate_parties text[],
	lower_kind text, lower_id text, upper_kind text, upper_id text
) returns boolean
language plpgsql volatile security definer
set search_path = pg_catalog, public
as $$
begin
	if not public.dispatch_rule_project_writing() then
		return true;
	end if;
	perform 1 from (
		with locked_keys as (
			select upper_kind as kind, upper_id as id
			where upper_kind is not null and upper_id is not null
			union
			select child.kind, child.id
			from unnest(candidate_kinds, candidate_ids, candidate_projects, candidate_parties) owner(kind, id, project_key, parties)
			join public.graph_nodes child
			  on child.kind in ('ask_block', 'comment_block', 'message_block')
			 and (split_part(split_part(child.id, '#', 1), '/', 1) || '/' ||
			      split_part(split_part(child.id, '#', 1), '/', 2)) = owner.kind || '/' || owner.id
			 and split_part(split_part(child.id, '#', 1), '/', 1) = owner.kind
			 and split_part(split_part(child.id, '#', 1), '/', 2) = owner.id
			where (owner.project_key is not null or owner.parties is not null)
			  and (lower_kind is null or (child.kind collate "C", child.id collate "C") > (lower_kind collate "C", lower_id collate "C"))
			  and (upper_kind is null or (child.kind collate "C", child.id collate "C") <= (upper_kind collate "C", upper_id collate "C"))
		)
		select 1 from public.graph_nodes held
		join locked_keys k on k.kind = held.kind and k.id = held.id
		where (lower_kind is null or (held.kind collate "C", held.id collate "C") > (lower_kind collate "C", lower_id collate "C"))
		  and (upper_kind is null or (held.kind collate "C", held.id collate "C") <= (upper_kind collate "C", upper_id collate "C"))
		order by held.kind collate "C", held.id collate "C"
		for update of held
	) locked;
	return true;
end $$;

create function public.dispatch_viewer_project_keys() returns text[]
language sql stable security definer
set search_path = pg_catalog, public
begin atomic
	select coalesce(array_agg(distinct listed.key), '{}'::text[])
	from (
		select seen.key from unnest(public.dispatch_viewer_sees()) as seen(key)
		union all
		select open_project.key from public.projects open_project
		where public.dispatch_viewer_open() and open_project.visibility = 'public'
	) listed;
end;

create function public.dispatch_viewer_projects() returns text[]
language sql stable security definer
set search_path = pg_catalog, public
begin atomic
	select case when public.dispatch_rule_project_reading() then public.dispatch_viewer_project_keys() end;
end;

create function public.dispatch_rule_project_columns(table_name text) returns text[]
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
	when $1 in ('artifact_retirements', 'artifact_reviews', 'artifact_versions', 'artifacts', 'ask_block_refs',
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

create function public.dispatch_rule_project_of_issue(issue_key text) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when current_setting('transaction_isolation') = 'read committed' then seen.project_key
			else (
				select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
				from (select (
					select array[locked.project_key]
					from (select s.project_key from public.issues s where s.key = $1 for share of s skip locked) locked
				) as found offset 0) held)
		end
	from (select s.project_key from public.issues s where s.key = $1 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_artifact(issue_key text, project_key text) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case when $1 is not null then public.dispatch_rule_project_of_issue($1) else $2 end;
end;

create function public.dispatch_rule_project_of_document(artifact_id uuid) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when current_setting('transaction_isolation') = 'read committed' then
				case when (select public.dispatch_rule_project_reading())
					then coalesce(seen.rule_project, public.dispatch_rule_project_of_artifact(seen.issue_key, seen.project_key))
					else public.dispatch_rule_project_of_artifact(seen.issue_key, seen.project_key) end
			else (
				select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
				from (select (
					select array[case when (select public.dispatch_rule_project_reading())
						then coalesce(locked.rule_project, public.dispatch_rule_project_of_artifact(locked.issue_key, locked.project_key))
						else public.dispatch_rule_project_of_artifact(locked.issue_key, locked.project_key) end]
					from (select s.issue_key, s.project_key, s.rule_project from public.artifacts s where s.id = $1 for share of s skip locked) locked
				) as found offset 0) held)
		end
	from (select s.issue_key, s.project_key, s.rule_project from public.artifacts s where s.id = $1 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_document_by_ref_key(ref_key text) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when current_setting('transaction_isolation') = 'read committed' then
				case when (select public.dispatch_rule_project_reading())
					then coalesce(seen.rule_project, public.dispatch_rule_project_of_artifact(seen.issue_key, seen.project_key))
					else public.dispatch_rule_project_of_artifact(seen.issue_key, seen.project_key) end
			else (
				select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
				from (select (
					select array[case when (select public.dispatch_rule_project_reading())
						then coalesce(locked.rule_project, public.dispatch_rule_project_of_artifact(locked.issue_key, locked.project_key))
						else public.dispatch_rule_project_of_artifact(locked.issue_key, locked.project_key) end]
					from (select s.issue_key, s.project_key, s.rule_project from public.artifacts s where s.ref_key = $1 for share of s skip locked) locked
				) as found offset 0) held)
		end
	from (select s.issue_key, s.project_key, s.rule_project from public.artifacts s where s.ref_key = $1 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_issue_or_document(issue_key text, artifact_id uuid) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case when $1 is not null then public.dispatch_rule_project_of_issue($1)
		else public.dispatch_rule_project_of_document($2) end;
end;

create function public.dispatch_rule_project_of_ask(ask_id uuid) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when current_setting('transaction_isolation') = 'read committed' then
				case when (select public.dispatch_rule_project_reading())
					then coalesce(seen.rule_project, public.dispatch_rule_project_of_issue_or_document(seen.issue_key, seen.artifact_id))
					else public.dispatch_rule_project_of_issue_or_document(seen.issue_key, seen.artifact_id) end
			else (
				select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
				from (select (
					select array[case when (select public.dispatch_rule_project_reading())
						then coalesce(locked.rule_project, public.dispatch_rule_project_of_issue_or_document(locked.issue_key, locked.artifact_id))
						else public.dispatch_rule_project_of_issue_or_document(locked.issue_key, locked.artifact_id) end]
					from (select s.issue_key, s.artifact_id, s.rule_project from public.asks s where s.id = $1 for share of s skip locked) locked
				) as found offset 0) held)
		end
	from (select s.issue_key, s.artifact_id, s.rule_project from public.asks s where s.id = $1 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_comment(comment_id uuid) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when current_setting('transaction_isolation') = 'read committed' then
				case when (select public.dispatch_rule_project_reading())
					then coalesce(seen.rule_project, public.dispatch_rule_project_of_issue_or_document(seen.issue_key, seen.artifact_id))
					else public.dispatch_rule_project_of_issue_or_document(seen.issue_key, seen.artifact_id) end
			else (
				select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
				from (select (
					select array[case when (select public.dispatch_rule_project_reading())
						then coalesce(locked.rule_project, public.dispatch_rule_project_of_issue_or_document(locked.issue_key, locked.artifact_id))
						else public.dispatch_rule_project_of_issue_or_document(locked.issue_key, locked.artifact_id) end]
					from (select s.issue_key, s.artifact_id, s.rule_project from public.comments s where s.id = $1 for share of s skip locked) locked
				) as found offset 0) held)
		end
	from (select s.issue_key, s.artifact_id, s.rule_project from public.comments s where s.id = $1 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_message_source(message_id uuid) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case when current_setting('transaction_isolation') = 'read committed' then seen.source_project
		else (select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
			from (select (select array[locked.source_project] from
				(select s.source_project from public.messages s where s.id = $1 for share of s skip locked) locked) as found offset 0) held)
		end
	from (select s.source_project from public.messages s where s.id = $1 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_message(message_id uuid) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when current_setting('transaction_isolation') = 'read committed' then
				case when (select public.dispatch_rule_project_reading())
					then coalesce(seen.rule_project, public.dispatch_rule_project_of_issue(seen.issue_key))
					else public.dispatch_rule_project_of_issue(seen.issue_key) end
			else (
				select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
				from (select (
					select array[case when (select public.dispatch_rule_project_reading())
						then coalesce(locked.rule_project, public.dispatch_rule_project_of_issue(locked.issue_key))
						else public.dispatch_rule_project_of_issue(locked.issue_key) end]
					from (select s.issue_key, s.rule_project from public.messages s where s.id = $1 for share of s skip locked) locked
				) as found offset 0) held)
		end
	from (select s.issue_key, s.rule_project from public.messages s where s.id = $1 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_check_result(result_id uuid) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when current_setting('transaction_isolation') = 'read committed' then
				case when (select public.dispatch_rule_project_reading())
					then coalesce(seen.rule_project, public.dispatch_rule_project_of_issue(seen.issue_key))
					else public.dispatch_rule_project_of_issue(seen.issue_key) end
			else (
				select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
				from (select (
					select array[case when (select public.dispatch_rule_project_reading())
						then coalesce(locked.rule_project, public.dispatch_rule_project_of_issue(locked.issue_key))
						else public.dispatch_rule_project_of_issue(locked.issue_key) end]
					from (select s.issue_key, s.rule_project from public.check_results s where s.id = $1 for share of s skip locked) locked
				) as found offset 0) held)
		end
	from (select s.issue_key, s.rule_project from public.check_results s where s.id = $1 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_node_check(node_kind text, node_id text) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case when current_setting('transaction_isolation') = 'read committed'
			then public.dispatch_rule_project_of_issue(seen.check_issue_key)
		else (select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
			from (select (select array[public.dispatch_rule_project_of_issue(locked.check_issue_key)] from
				(select s.check_issue_key from public.check_results s
					where $1 = 'result' and s.id = public.dispatch_uuid_of($2) for share of s skip locked) locked) as found offset 0) held)
		end
	from (select s.check_issue_key from public.check_results s
		where $1 = 'result' and s.id = public.dispatch_uuid_of($2) for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_event_row(project_key text, issue_key text, artifact_id uuid, event_type text, payload jsonb) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
		when $1 is not null then $1
		when $2 is not null then public.dispatch_rule_project_of_issue($2)
		when $3 is not null then public.dispatch_rule_project_of_document($3)
		when $4 = 'references.published' then public.dispatch_rule_project_of_document(public.dispatch_uuid_of($5->>'artifact_id'))
	end;
end;

create function public.dispatch_rule_project_of_event(event_id bigint) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when current_setting('transaction_isolation') = 'read committed' then
				case when (select public.dispatch_rule_project_reading())
					then coalesce(seen.rule_project, public.dispatch_rule_project_of_event_row(seen.project_key, seen.issue_key, seen.artifact_id, seen.type, seen.payload))
					else public.dispatch_rule_project_of_event_row(seen.project_key, seen.issue_key, seen.artifact_id, seen.type, seen.payload) end
			else (
				select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
				from (select (
					select array[case when (select public.dispatch_rule_project_reading())
						then coalesce(locked.rule_project, public.dispatch_rule_project_of_event_row(locked.project_key, locked.issue_key, locked.artifact_id, locked.type, locked.payload))
						else public.dispatch_rule_project_of_event_row(locked.project_key, locked.issue_key, locked.artifact_id, locked.type, locked.payload) end]
					from (select s.project_key, s.issue_key, s.artifact_id, s.type, s.payload, s.rule_project from public.events s where s.id = $1 for share of s skip locked) locked
				) as found offset 0) held)
		end
	from (select s.project_key, s.issue_key, s.artifact_id, s.type, s.payload, s.rule_project from public.events s where s.id = $1 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_going_request(request_id uuid) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when current_setting('transaction_isolation') = 'read committed' then nullif(seen.project, '')
			else (
				select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
				from (select (
					select array[nullif(locked.project, '')]
					from (select s.project from public.going_requests s where s.id = $1 for share of s skip locked) locked
				) as found offset 0) held)
		end
	from (select s.project from public.going_requests s where s.id = $1 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_block_node(node_id text) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when matched.locked = 0 or matched.locked < matched.counted
				or matched.with_project < matched.locked or matched.projects <> 1 then null
			when current_setting('transaction_isolation') = 'read committed' then matched.project
			else (
				select case
						when held.locked < matched.locked then public.dispatch_rule_project_refuse()
						when held.with_project < held.locked or held.projects <> 1 then null
						else held.project
					end
				from (
					select count(*) as locked, count(each_match.project) as with_project,
						count(distinct each_match.project) as projects, min(each_match.project) as project
					from (
						select public.dispatch_rule_project_of_document(locked_block.artifact_id) as project
						from (select s.artifact_id from public.document_blocks s where s.node_id = $1 for share of s skip locked) locked_block
					) each_match
				) held)
		end
	from (
		select count(*) as locked, count(each_match.project) as with_project,
			count(distinct each_match.project) as projects, min(each_match.project) as project,
			(select count(*) from public.document_blocks c where c.node_id = $1) as counted
		from (
			select public.dispatch_rule_project_of_document(seen_block.artifact_id) as project
			from (select s.artifact_id from public.document_blocks s where s.node_id = $1 for key share of s skip locked) seen_block
		) each_match
	) matched;
end;

create function public.dispatch_rule_project_of_node(node_kind text, node_id text) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when $1 = 'component' then split_part($2, '/', 1)
			when $1 = 'result' then public.dispatch_rule_project_of_check_result(public.dispatch_uuid_of($2))
			when target.kind is null then null
			else (
				select case
						when current_setting('transaction_isolation') = 'read committed' then seen.project_key
						else (
							select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
							from (select (
								select array[locked.project_key]
								from (select s.project_key from public.graph_nodes s where s.kind = target.kind and s.id = target.id for share of s skip locked) locked
							) as found offset 0) held)
					end
				from (select s.project_key from public.graph_nodes s where s.kind = target.kind and s.id = target.id for key share of s skip locked) seen)
		end
	from (select
		case
			when $1 in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'lens', 'risk', 'constraint', 'interaction') then $1
			when $1 in ('ask_block', 'comment_block', 'message_block') then split_part(split_part($2, '#', 1), '/', 1)
		end as kind,
		case
			when $1 in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'lens', 'risk', 'constraint', 'interaction') then $2
			when $1 in ('ask_block', 'comment_block', 'message_block') then split_part(split_part($2, '#', 1), '/', 2)
		end as id
		offset 0) target;
end;

create function public.dispatch_rule_project_of_ref_end(from_end boolean, end_kind text, end_id text) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
		when $1 then case $2
			when 'comment' then public.dispatch_rule_project_of_comment(addressed.id)
			when 'ask' then public.dispatch_rule_project_of_ask(addressed.id)
			when 'message' then public.dispatch_rule_project_of_message(addressed.id)
			when 'artifact' then public.dispatch_rule_project_of_document(addressed.id)
		end
		else case $2
			when 'issue' then public.dispatch_rule_project_of_issue($3)
			when 'artifact' then public.dispatch_rule_project_of_document_by_ref_key($3)
			when 'ask' then public.dispatch_rule_project_of_ask(addressed.id)
			when 'comment' then public.dispatch_rule_project_of_comment(addressed.id)
			when 'message' then public.dispatch_rule_project_of_message(addressed.id)
			when 'block' then public.dispatch_rule_project_of_block_node($3)
			when 'component' then split_part($3, '/', 1)
			when 'comment_block' then public.dispatch_rule_project_of_comment(addressed.id)
			when 'ask_block' then public.dispatch_rule_project_of_ask(addressed.id)
			when 'message_block' then public.dispatch_rule_project_of_message(addressed.id)
			when 'result' then public.dispatch_rule_project_of_check_result(addressed.id)
		end
	end
	from (select case when $2 in ('comment_block', 'ask_block', 'message_block')
		then split_part(split_part($3, '#', 1), '/', 2) else $3 end as id offset 0) source
	cross join lateral (select case when source.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
		then source.id::uuid end as id offset 0) addressed;
end;

create function public.dispatch_rule_project_of_workflow_node(node_kind text, node_id text, node_attributes jsonb) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when $3 ->> 'issue' is not null then public.dispatch_rule_project_of_issue($3 ->> 'issue')
			when newest.seq is null then null
			else (
				select case
						when current_setting('transaction_isolation') = 'read committed' then public.dispatch_rule_project_of_issue(seen.to_id)
						else (
							select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
							from (select (
								select array[public.dispatch_rule_project_of_issue(locked.to_id)]
								from (select s.to_id from public.workflow_tuples s where s.seq = newest.seq for share of s skip locked) locked
							) as found offset 0) held)
					end
				from (select s.to_id from public.workflow_tuples s where s.seq = newest.seq for key share of s skip locked) seen)
		end
	from (select (
		select part_of.seq from public.workflow_tuples part_of
		where $3 ->> 'issue' is null and part_of.from_kind = $1 and part_of.from_id = $2
			and part_of.kind = 'part_of' and part_of.to_kind = 'issue'
		order by part_of.seq desc limit 1
	) as seq offset 0) newest;
end;

create function public.dispatch_rule_project_of_workflow_tuple(from_kind text, from_id text) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when current_setting('transaction_isolation') = 'read committed' then
				case when (select public.dispatch_rule_project_reading())
					then coalesce(seen.rule_project, public.dispatch_rule_project_of_workflow_node($1, $2, seen.attributes))
					else public.dispatch_rule_project_of_workflow_node($1, $2, seen.attributes) end
			else (
				select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
				from (select (
					select array[case when (select public.dispatch_rule_project_reading())
						then coalesce(locked.rule_project, public.dispatch_rule_project_of_workflow_node($1, $2, locked.attributes))
						else public.dispatch_rule_project_of_workflow_node($1, $2, locked.attributes) end]
					from (select s.attributes, s.rule_project from public.workflow_nodes s where s.kind = $1 and s.id = $2 for share of s skip locked) locked
				) as found offset 0) held)
		end
	from (select s.attributes, s.rule_project from public.workflow_nodes s where s.kind = $1 and s.id = $2 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_pull_request(repo text, number integer) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case
			when current_setting('transaction_isolation') = 'read committed' then
				case when (select public.dispatch_rule_project_reading())
					then coalesce(seen.rule_project, public.dispatch_rule_project_of_issue(seen.issue_key))
					else public.dispatch_rule_project_of_issue(seen.issue_key) end
			else (
				select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
				from (select (
					select array[case when (select public.dispatch_rule_project_reading())
						then coalesce(locked.rule_project, public.dispatch_rule_project_of_issue(locked.issue_key))
						else public.dispatch_rule_project_of_issue(locked.issue_key) end]
					from (select s.issue_key, s.rule_project from public.pull_request_heads s where s.repo = $1 and s.number = $2 for share of s skip locked) locked
				) as found offset 0) held)
		end
	from (select s.issue_key, s.rule_project from public.pull_request_heads s where s.repo = $1 and s.number = $2 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_embedding_window(window_kind text, owner_key text) returns text
language sql volatile security invoker
set search_path = pg_catalog, public
begin atomic
	select case $1
		when 'document_block' then public.dispatch_rule_project_of_document(public.dispatch_uuid_of($2))
		when 'comment_block' then public.dispatch_rule_project_of_comment(public.dispatch_uuid_of(split_part($2, '/', 2)))
		when 'message_block' then public.dispatch_rule_project_of_message(public.dispatch_uuid_of(split_part($2, '/', 2)))
		when 'ask_part' then public.dispatch_rule_project_of_ask(public.dispatch_uuid_of(split_part($2, '/', 2)))
	end;
end;

create function public.dispatch_rule_project_of_message_party(message_id uuid) returns text
language sql volatile security invoker set search_path = pg_catalog, public
begin atomic
	select case when current_setting('transaction_isolation') = 'read committed'
			then case when seen.issue_key is null then seen.source_project end
		else (select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
			from (select (select array[case when locked.issue_key is null then locked.source_project end]
				from (select s.issue_key, s.source_project from public.messages s where s.id=$1 for share of s skip locked) locked) as found offset 0) held)
		end
	from (select s.issue_key, s.source_project from public.messages s where s.id=$1 for key share of s skip locked) seen;
end;

-- Ownership can change without a dependent repair, so this fact must not depend on a node row.
create function public.dispatch_rule_project_of_node_source(node_kind text, node_id text) returns text
language sql volatile security invoker set search_path = pg_catalog, public
begin atomic
	select case $1
		when 'message' then public.dispatch_rule_project_of_message_source(public.dispatch_uuid_of($2))
		when 'message_block' then public.dispatch_rule_project_of_message_source(public.dispatch_uuid_of(split_part(split_part($2, '#', 1), '/', 2)))
	end;
end;

create function public.dispatch_rule_project_of_ref_source(from_end boolean, end_kind text, end_id text) returns text
language sql volatile security invoker set search_path = pg_catalog, public
begin atomic
	select case when $2='message' then public.dispatch_rule_project_of_message_party(
		case when $3 ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then $3::uuid end)
		when not $1 and $2='message_block' then public.dispatch_rule_project_of_message_party(
			case when split_part(split_part($3,'#',1),'/',2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
				then split_part(split_part($3,'#',1),'/',2)::uuid end) end;
end;

create function public.dispatch_rule_project_of_event_source_row(project_key text, issue_key text, artifact_id uuid, event_type text, payload jsonb) returns text
language sql volatile security invoker set search_path = pg_catalog, public
begin atomic
	select case when $1 is null and $2 is null and $3 is null and $4 like 'message.%'
		then public.dispatch_rule_project_of_message_source(public.dispatch_uuid_of(coalesce($5->>'message_id',$5->>'id'))) end;
end;

create function public.dispatch_rule_project_of_event_source(event_id bigint) returns text
language sql volatile security invoker set search_path = pg_catalog, public
begin atomic
	select case when current_setting('transaction_isolation')='read committed'
		then case when (select public.dispatch_rule_project_reading())
			then coalesce(seen.source_rule_project, public.dispatch_rule_project_of_event_source_row(seen.project_key,seen.issue_key,seen.artifact_id,seen.type,seen.payload))
			else public.dispatch_rule_project_of_event_source_row(seen.project_key,seen.issue_key,seen.artifact_id,seen.type,seen.payload) end
		else (select case when held.found is null then public.dispatch_rule_project_refuse() else held.found[1] end
			from (select (select array[case when (select public.dispatch_rule_project_reading())
				then coalesce(locked.source_rule_project, public.dispatch_rule_project_of_event_source_row(locked.project_key,locked.issue_key,locked.artifact_id,locked.type,locked.payload))
				else public.dispatch_rule_project_of_event_source_row(locked.project_key,locked.issue_key,locked.artifact_id,locked.type,locked.payload) end]
				from (select s.project_key,s.issue_key,s.artifact_id,s.type,s.payload,s.source_rule_project
					from public.events s where s.id=$1 for share of s skip locked) locked) as found offset 0) held)
		end
	from (select s.project_key,s.issue_key,s.artifact_id,s.type,s.payload,s.source_rule_project
		from public.events s where s.id=$1 for key share of s skip locked) seen;
end;

create function public.dispatch_rule_project_of_window_source(window_kind text, owner_key text) returns text
language sql volatile security invoker set search_path = pg_catalog, public
begin atomic
	select case when $1='message_block'
		then public.dispatch_rule_project_of_message_party(public.dispatch_uuid_of(split_part($2,'/',2))) end;
end;

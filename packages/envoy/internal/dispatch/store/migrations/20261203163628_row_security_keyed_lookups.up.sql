-- 20261203163628_row_security_keyed_lookups.up.sql — evaluate each id-keyed row-security rule
-- function's predicate only on the row its key finds.
--
-- The id-keyed rule functions of row security (20261128165628_row_security_functions and
-- 20261202081226_row_security_project_controllers) look up a parent row by its key and
-- apply that parent's visibility rule. Each is declared at cost 0.0001 so generic plans keep the
-- owner's scan choices. Where a function tests its rule in the WHERE clause beside the key
-- equality (`exists (select 1 from T seen where seen.id = $1 and rule(...))`), the rule's
-- declared cost sits below the key equality's cost, so in a sequential scan of the parent table
-- Postgres evaluates the rule on every parent row before testing the key. Under a sequential scan
-- of a child table, each policy call then scans the parent and evaluates the rule on every parent
-- row, making the statement quadratic in the tables' sizes.
--
-- This migration replaces those twelve functions so the rule runs only on the row the key finds:
--
-- - Twelve lookups key on a primary key or unique constraint:
--   dispatch_going_request_id_visible (going_requests.id, PK),
--   dispatch_issue_visible (issues.key, PK),
--   dispatch_artifact_visible (artifacts.id, PK),
--   dispatch_comment_visible (comments.id, PK),
--   dispatch_ask_visible (asks.id, PK),
--   dispatch_event_visible (events.id, PK),
--   dispatch_check_result_visible (check_results.id, PK),
--   dispatch_workflow_node_visible (issues.key, PK),
--   dispatch_workflow_tuple_visible (workflow_nodes (kind, id), PK),
--   dispatch_message_id_visible (messages.id, PK),
--   dispatch_search_record_id_visible (search_records.id, PK),
--   and the artifact arm of dispatch_ref_visible (artifacts.ref_key, UNIQUE).
--   Each moves the rule into the target list of a scalar subquery wrapped in coalesce(..., false):
--   `select coalesce((select rule(seen.cols) from T seen where seen.key = $1), false)`.
--   A missing row or a rule returning null yields false, matching `exists`.
--
-- - The block arm of dispatch_ref_visible keys on document_blocks.node_id, which has a non-unique
--   hash index rather than a unique constraint. A scalar subquery would error if two rows shared a
--   node_id, so it uses an optimization fence (`exists (select 1 from (select seen.artifact_id
--   from public.document_blocks seen where seen.node_id = p_to_id offset 0) k where
--   public.dispatch_artifact_visible(k.artifact_id))`), running the key scan before the rule while
--   tolerating multiple matching rows.
--
-- Every function keeps its signature, language, volatility, parallel safety, security definer,
-- search_path and cost declaration unchanged.
--
-- CREATE OR REPLACE FUNCTION writes only the function's row in pg_proc and takes no table lock.
-- It neither reads, rewrites nor refuses any row. Rollback is an image
-- rollback: the functions keep their signatures and answers, and the release before row security
-- runs as the owner and meets no policy.
--
-- It names no role, so it comes before 20261211150005_dispatch_app_role.
-- A reference to a recorded result uses the same result rule as a graph tuple's end
-- (dispatch_node_visible, restated by 20261207104632 and 20261208173638): both the result's own
-- issue and its check's issue, each through dispatch_issue_visible. A result has no graph_nodes
-- row, so the rule probes check_results itself by uuid.

create or replace function public.dispatch_going_request_id_visible(request_id uuid) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_going_request_visible(seen.project, seen.author)
		from public.going_requests seen
		where seen.id = $1), false)
$$;

create or replace function public.dispatch_issue_visible(issue_key text) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_sees_project(seen.project_key)
		from public.issues seen
		where seen.key = $1), false)
$$;

create or replace function public.dispatch_artifact_visible(artifact_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_artifact_row_visible(seen.issue_key, seen.project_key, seen.session_id)
		from public.artifacts seen
		where seen.id = $1), false)
$$;

create or replace function public.dispatch_comment_visible(comment_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_issue_or_document_visible(seen.issue_key, seen.artifact_id)
		from public.comments seen
		where seen.id = $1), false)
$$;

create or replace function public.dispatch_ask_visible(ask_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_issue_or_document_visible(seen.issue_key, seen.artifact_id)
		from public.asks seen
		where seen.id = $1), false)
$$;

create or replace function public.dispatch_event_visible(event_id bigint) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_event_row_visible(seen.project_key, seen.issue_key, seen.artifact_id, seen.type, seen.payload)
		from public.events seen
		where seen.id = $1), false)
$$;

create or replace function public.dispatch_check_result_visible(result_id uuid) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_issue_visible(seen.issue_key)
		from public.check_results seen
		where seen.id = $1), false)
$$;

create or replace function public.dispatch_workflow_node_visible(node_kind text, node_id text, node_attributes jsonb, node_made_by jsonb) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or case
		when node.issue is not null then coalesce((
			select public.dispatch_sees_project(part_of.project_key)
			from public.issues part_of
			where part_of.key = node.issue), false)
		else ($4->>'kind' = 'session' and $4->>'id' = public.dispatch_viewer_session())
			or ($4->>'kind' = 'user' and public.dispatch_canonical_login($4->>'id') = public.dispatch_viewer_person())
			or public.dispatch_canonical_login($4->>'owner') = public.dispatch_viewer_person() end, false)
	from (select coalesce($3->>'issue', (
		select part_of.to_id from public.workflow_tuples part_of
		where part_of.from_kind = $1 and part_of.from_id = $2 and part_of.kind = 'part_of' and part_of.to_kind = 'issue'
		order by part_of.seq desc limit 1)) as issue) node
$$;

create or replace function public.dispatch_workflow_tuple_visible(from_kind text, from_id text) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_workflow_node_visible(seen.kind, seen.id, seen.attributes, seen.made_by)
		from public.workflow_nodes seen
		where seen.kind = $1 and seen.id = $2), false)
$$;

create or replace function public.dispatch_message_id_visible(message_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_message_row_visible(seen.id, seen.issue_key, seen.author, seen.target, seen.in_reply_to)
		from public.messages seen
		where seen.id = $1), false)
$$;

create or replace function public.dispatch_ref_visible(p_from_kind text, p_from_id text, p_to_kind text, p_to_id text) returns boolean
language plpgsql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
declare
	from_ok boolean;
	to_ok boolean;
begin
	from_ok := case p_from_kind
		when 'comment' then public.dispatch_comment_visible(public.dispatch_uuid_of(p_from_id))
		when 'ask' then public.dispatch_ask_visible(public.dispatch_uuid_of(p_from_id))
		when 'message' then public.dispatch_message_id_visible(public.dispatch_uuid_of(p_from_id))
		when 'artifact' then public.dispatch_artifact_visible(public.dispatch_uuid_of(p_from_id))
		else public.dispatch_viewer_open() end;
	if not coalesce(from_ok, false) then
		return false;
	end if;
	to_ok := case p_to_kind
		when 'issue' then public.dispatch_issue_visible(p_to_id)
		when 'artifact' then coalesce((
			select public.dispatch_artifact_row_visible(seen.issue_key, seen.project_key, seen.session_id)
			from public.artifacts seen
			where seen.ref_key = p_to_id), false)
		when 'ask' then public.dispatch_ask_visible(public.dispatch_uuid_of(p_to_id))
		when 'comment' then public.dispatch_comment_visible(public.dispatch_uuid_of(p_to_id))
		when 'message' then public.dispatch_message_id_visible(public.dispatch_uuid_of(p_to_id))
		when 'block' then exists (
			select 1 from (
				select seen.artifact_id from public.document_blocks seen
				where seen.node_id = p_to_id offset 0) k
			where public.dispatch_artifact_visible(k.artifact_id))
		when 'component' then public.dispatch_sees_project(split_part(p_to_id, '/', 1))
		when 'comment_block' then public.dispatch_comment_visible(public.dispatch_uuid_of(split_part(split_part(p_to_id, '#', 1), '/', 2)))
		when 'ask_block' then public.dispatch_ask_visible(public.dispatch_uuid_of(split_part(split_part(p_to_id, '#', 1), '/', 2)))
		when 'message_block' then public.dispatch_message_id_visible(public.dispatch_uuid_of(split_part(split_part(p_to_id, '#', 1), '/', 2)))
		when 'result' then public.dispatch_node_visible('result', p_to_id, null, null)
		else public.dispatch_viewer_open() end;
	return coalesce(to_ok, false);
end;
$$;

create or replace function public.dispatch_search_record_id_visible(search_id uuid) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_search_record_visible(seen.filters, seen.caller_kind, seen.caller_id)
		from public.search_records seen
		where seen.id = $1), false)
$$;

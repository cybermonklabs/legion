-- 20261208173638_message_source_rules.up.sql — a conversation message that carries a project's text passes a viewer only while that viewer sees the project too.
--
-- 20261208164633_message_source_project gives a message on no issue the project whose text it
-- carries (messages.source_project): a Rewrite's side question names the ask it rewrites, and every
-- reply in its thread copies the project. Such a message stays a conversation message: its rule is
-- still its conversation's parties (dispatch_message_visible, access.PartyClause), and the project
-- is a second condition beside them, never a replacement, so the project's other members do not
-- read a conversation they are no party of, and a party that no longer sees the project no longer
-- reads the text it was sent while it did. A message with no source project, every direct message
-- among them, is judged as before.
--
-- dispatch_message_source_visible is that second condition, keyed by the message's id: the fast
-- path, else the project rule (dispatch_sees_project) over the source project the message row holds,
-- read by messages' primary key as the owner, so no policy reads messages under row security to
-- reach it and none recurses. A message with no source project passes, and so does an id no row
-- holds, as the row of a message's own insert is to its WITH CHECK: that row is the writer's, judged
-- by its other rules, and every read of it once stored meets the condition.
--
-- Three rules ask it, each restated with that condition alone added:
--
--   - dispatch_message_row_visible, messages' policy and the rule every row that belongs to a
--     message asks (dispatch_message_id_visible: message_deliveries, message_blocks,
--     message_block_state, message_block_refs, message_send_request_keys, post_body_history,
--     search_term_queue; references through dispatch_ref_visible; embeddings through
--     dispatch_embedding_visible and dispatch_embedding_window_visible), and the owner lookups and
--     search candidates that apply messages' policy themselves: a message on no issue passes its
--     conversation and its source project.
--   - dispatch_node_visible, graph_nodes' policy and through dispatch_tuple_end_visible
--     graph_tuples': a message node, which holds the conversation's parties and no project, passes
--     its parties and its message's source project, and so does a block of a message, through the
--     message that owns it. Every other arm, the signature, the settings and the fast path are
--     20261207104632's, word for word.
--     The result arm of that definition also reads the recorded result's issue and its check's
--     issue through dispatch_issue_visible, with no graph_nodes row required for the result.
--   - dispatch_event_row_visible, events' policy: an event of no owner whose type is a message's
--     (message.created, message.answered, message.delivery and the rest of message.*) passes the
--     session it is addressed to and the source project of the message it names, by the key the
--     outbox reads it by (payload message_id, else id).
--     An ownerless references.published passes the document named in its payload through
--     dispatch_artifact_visible, with dispatch_uuid_of refusing a malformed id as no document.
--     The event keeps every owner column NULL, so it enters neither an owner's history nor its
--     activity, and its payload carries no actor or session. Global log reads and live frames
--     apply events' own policy, so only readers of that document learn its publication.
--     Project, issue and document owner columns still take precedence. Every other arm is
--     20261128165628's.
--
-- Each keeps its signature, language, volatility, cost, security definer and search_path, so every
-- policy, lookup and caller calls it as before and keeps its plan: the new probe is by primary key
-- inside a function that runs as its owner. With no private project, an open viewer passes the
-- policy's fast path before any of these is called, so that viewer reads nothing more.
--
-- CREATE FUNCTION and CREATE OR REPLACE FUNCTION write pg_proc alone and take no lock of SHARE or
-- stronger on any table. It neither reads, rewrites nor refuses any row.
-- Rollback is an image rollback: the release before this one runs as the owner and meets no policy.
--
-- It comes after 20261208164633, whose column these bodies read, and it names no role, so it comes
-- before 20261211150005_dispatch_app_role.

create function public.dispatch_message_source_visible(message_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (
		select seen.source_project is null or public.dispatch_sees_project(seen.source_project)
		from public.messages seen
		where seen.id = $1), true)
$$;

create or replace function public.dispatch_message_row_visible(message_id uuid, issue_key text, message_author jsonb, message_target text, message_in_reply_to uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce(case when $2 is not null then public.dispatch_issue_visible($2)
		else public.dispatch_message_visible($1, $3, $4, $5) and public.dispatch_message_source_visible($1) end, false)
$$;

create or replace function public.dispatch_node_visible(node_kind text, node_id text, node_project text, node_parties text[]) returns boolean
language plpgsql stable cost 10000 security definer set search_path = pg_catalog, public
as $$
declare
	owner_found boolean;
	owner_project text;
	owner_parties text[];
	viewer jsonb;
begin
	if public.dispatch_viewer_open() and not public.dispatch_viewer_private() then
		return true;
	end if;
	case node_kind
	when 'issue', 'artifact', 'ask', 'comment', 'message', 'block' then
		return coalesce(case when node_project is not null then public.dispatch_sees_project(node_project)
			when node_parties is not null then public.dispatch_party_visible(node_parties)
				and (node_kind <> 'message' or public.dispatch_message_source_visible(public.dispatch_uuid_of(node_id)))
			else false end, false);
	when 'result' then
		return coalesce((
			select public.dispatch_issue_visible(seen.issue_key) and public.dispatch_issue_visible(seen.check_issue_key)
			from public.check_results seen
			where seen.id = public.dispatch_uuid_of(node_id)), false);
	when 'ask_block', 'comment_block', 'message_block' then
		select true, owner_item.project_key, owner_item.parties into owner_found, owner_project, owner_parties
		from public.graph_nodes owner_item
		where owner_item.kind = split_part(split_part(node_id, '#', 1), '/', 1) and owner_item.id = split_part(split_part(node_id, '#', 1), '/', 2);
		return coalesce(owner_found and case when owner_project is not null then public.dispatch_sees_project(owner_project)
			when owner_parties is not null then public.dispatch_party_visible(owner_parties)
				and (node_kind <> 'message_block' or public.dispatch_message_source_visible(public.dispatch_uuid_of(split_part(split_part(node_id, '#', 1), '/', 2))))
			else false end, false);
	when 'component' then
		return coalesce(public.dispatch_sees_project(split_part(node_id, '/', 1)), false);
	when 'person' then
		viewer := public.dispatch_viewer();
		return /* project access: PersonClause */ coalesce((coalesce((viewer->>'all')::boolean, false) or coalesce((viewer->>'open')::boolean, false) or (node_id) = viewer->>'person'
				or exists (
					select 1 from jsonb_array_elements_text(viewer->'sees') as sees (key)
					join public.projects seen on seen.key = sees.key
					where /* project access: PersonSeesProjectSQL */ (seen.owner = (node_id)
				or exists (
					select 1 from public.project_access listed
					where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = (node_id)
					offset 0)
				or exists (
					select 1
					from public.project_access listed
					join public.access_group_members member on member.group_name = listed.principal
					where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = (node_id)
					offset 0)
				or (seen.visibility = 'public' and (select person_kind.member_kind from public.people person_kind where person_kind.email = (node_id)) = 'full'))
					offset 0)), false);
	when 'session' then
		return coalesce(public.dispatch_session_visible(node_id), false);
	when 'role' then
		return coalesce(public.dispatch_role_visible(node_id), false);
	when 'page' then
		return coalesce(case split_part(node_id, '/', 1)
			when 'session' then public.dispatch_session_visible(substr(node_id, 9))
			when 'role' then public.dispatch_role_visible(substr(node_id, 6))
			else false end, false);
	when 'supertag', 'attribute', 'lens_kind' then
		return coalesce(public.dispatch_viewer_open() or public.dispatch_viewer_person() is not null
			or public.dispatch_viewer_session() is not null or coalesce(cardinality(public.dispatch_viewer_sees()), 0) > 0, false);
	when 'lens', 'risk', 'constraint', 'interaction' then
		return coalesce(case when node_project is not null then public.dispatch_sees_project(node_project)
			when node_parties is not null and node_kind <> 'interaction' then public.dispatch_party_visible(node_parties)
			when node_kind in ('constraint', 'interaction') then public.dispatch_viewer_open() or public.dispatch_viewer_person() is not null
				or public.dispatch_viewer_session() is not null or coalesce(cardinality(public.dispatch_viewer_sees()), 0) > 0
			else false end, false);
	else
		return false;
	end case;
end;
$$;

create or replace function public.dispatch_event_row_visible(project_key text, issue_key text, artifact_id uuid, event_type text, payload jsonb) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce(case
		when $1 is not null then public.dispatch_sees_project($1)
		when $2 is not null then public.dispatch_issue_visible($2)
		when $3 is not null then public.dispatch_artifact_visible($3)
		when $4 in ('priority.updated', 'access_group.changed') then public.dispatch_viewer_open()
		when $4 = 'references.published' then public.dispatch_artifact_visible(public.dispatch_uuid_of($5->>'artifact_id'))
		else public.dispatch_session_content_visible(case when $5->>'target' like 'session:%' then substr($5->>'target', 9) else $5->>'session_id' end)
			and ($4 not like 'message.%' or public.dispatch_message_source_visible(public.dispatch_uuid_of(coalesce($5->>'message_id', $5->>'id'))))
	end, false)
$$;

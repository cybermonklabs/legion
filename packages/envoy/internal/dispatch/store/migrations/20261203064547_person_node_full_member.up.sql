-- 20261203064547_person_node_full_member.up.sql — graph_nodes' rule reads a person no people row
-- holds as a full member, as every other arm of the access rule does (INFRA-7328).
--
-- dispatch_node_visible (20261128165628_row_security_functions) judges a person's node by
-- access.PersonClause over the node's id: the person passes a viewer that is open, that is the
-- person, or that sees a project the person sees. Its public arm read the person's member kind as
-- (select member_kind from people ...) = 'full', which is NULL for a person no people row holds, so
-- such a person saw no public project there, and a limited member who sees a public project did not
-- read such a person's node, though she read the node of a full member on no access list.
-- access.Resolve (VisibleProjectsSQL) reads such a person as a full member for every credential, as
-- people.member_kind defaults to 'full', and so do store.RecordReachedProjects and the session
-- sight rules. The replacement reads the missing row as 'full' in that arm,
-- coalesce((select member_kind ...), 'full') = 'full', which is access.PersonClause as it renders
-- now; every other arm is the function as 20261128165628 wrote it, with the same arguments, result,
-- language, volatility, cost, security definer and search_path. access's
-- TestThePersonRuleReadsAPersonNoPeopleRowHoldsAsAFullMember holds the function, read through
-- graph_nodes' policy as dispatch_app, and the Go clause to the rule.
--
-- CREATE OR REPLACE FUNCTION writes the function's row of pg_proc alone and keeps its oid, owner
-- and privileges, so graph_nodes' policy, which names the function by its oid, and
-- dispatch_tuple_end_visible, which calls it by name, read the new body from the moment the
-- migration commits, and the census admits the migration at any table size (pgmigrate's
-- catalog-only kinds). It neither reads, rewrites nor refuses any row, and the census answers 0.
-- The release before this one runs as the owner, which meets no policy and calls the function for
-- no row, and a build of this release reads the function by the same name and arguments, so
-- rollback is an image rollback alone.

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
			else false end, false);
	when 'ask_block', 'comment_block', 'message_block' then
		select true, owner_item.project_key, owner_item.parties into owner_found, owner_project, owner_parties
		from public.graph_nodes owner_item
		where owner_item.kind = split_part(split_part(node_id, '#', 1), '/', 1) and owner_item.id = split_part(split_part(node_id, '#', 1), '/', 2);
		return coalesce(owner_found and case when owner_project is not null then public.dispatch_sees_project(owner_project)
			when owner_parties is not null then public.dispatch_party_visible(owner_parties)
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
				or (seen.visibility = 'public' and coalesce((select person_kind.member_kind from public.people person_kind where person_kind.email = (node_id)), 'full') = 'full'))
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
	when 'supertag', 'attribute' then
		return coalesce(public.dispatch_viewer_open() or public.dispatch_viewer_person() is not null
			or public.dispatch_viewer_session() is not null or coalesce(cardinality(public.dispatch_viewer_sees()), 0) > 0, false);
	else
		return false;
	end case;
end;
$$;

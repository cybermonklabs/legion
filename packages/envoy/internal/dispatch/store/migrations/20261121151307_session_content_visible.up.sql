-- 20261121151307_session_content_visible.up.sql — the session content rule's per-row decision.
--
-- access.SessionContentClause is the rule of a session's content: the transcript the live agent
-- view relays, and, through access.PartyClause, every conversation the session is a party of - a
-- file of its conversation and that file's node, an ask or a comment on such a file, a direct
-- message and the replies under it - since what a session writes can hold whatever it read.
-- When this migration was written, graph reads and reads of a direct message bound it. Now no
-- graph read of refs binds it, and the agent conversation read passes a direct message of no issue
-- without it (api's agentConversationRootsCTE); access.OwnedRowClause and access.ItemOwnerClause
-- bind it in search, in the seen-target checks and in refs' ask candidates. Written into each
-- statement as its own SQL, the rule's subqueries moved the backlink count's block-ref arms off
-- the indexes they are written for and read projects by a sequential scan once per row
-- (refs.TestBacklinkCountStatementReadsEveryArmThroughAnIndex). As SessionClause does with
-- session_clause_visible, the clause now answers the server's viewer, the viewer's own session and
-- an open viewer of a deployment that holds no private project in its own SQL, and asks this
-- function about every other row. Postgres never inlines it, since its body reads tables, and runs
-- it once per row it asks about; its declared cost, 0.0001, is what keeps the statements that bind
-- the clause on their indexes.
--
-- Its body was access.sessionContentFunctionBody as that rendered it when this migration was
-- written, the rule SessionContentClause's comment stated over the session ($1) and the visibility
-- argument ($2). Migration 20261121192718 replaced this function with the rule Go renders now,
-- which differs in the arm for a restricted member's own session whose listener sent no list:
-- this body passes such a session to any credential that lists no project (`not ($2 ? 'lists')`).
-- access.TestTheContentFunctionIsTheBodyGoRenders fails while the function a migrated database
-- holds differs from Go's text, so a change of the rule ships with a migration that replaces the
-- function. It declares no search_path, which would save and restore the setting on every call,
-- and names each table by its schema, as session_clause_visible does, so a caller whose
-- search_path puts another schema first is answered from public's rows all the same. This body is
-- text, which Postgres parses under the caller's search_path; since migration 20261212064519 the
-- function's body is stored parsed, its names bound when that migration created it.
-- access.TestTheRuleFunctionsReadTheirTablesWhateverTheCallersSearchPath requires a stored body and
-- checks the answer under a search_path that puts another schema first.
--
-- It reads the listener record only while route_roster's row has not passed its expires_at: a row
-- past it is a listener answer nobody asked again, whose lists may be older than a session's
-- credential, so the function judges the session as one whose listener sent no list
-- (access.TestAnExpiredListenerRecordListsNoProjectsForTheContentRule).
--
-- This creates a function. It neither reads, rewrites nor refuses any row.
-- Rollback is an image rollback alone: the release before this one does not call it.
-- replaces: 20261121151307_session_content_visible.up.sql sha256:ca1998f9b1a76acea6fa104fbea9b28d6a4e6ef6a6821b66c69353ede1ca4896
-- replaces: 20261121151307_session_content_visible.up.sql sha256:69d83306f75ea44a06d88474c07ae9baf16d7b6013feb896301ca814226f32dc
create function session_content_visible(session_id text, viewer jsonb) returns boolean
language sql stable cost 0.0001
as $$
select coalesce(not exists (
				select 1 from public.session_projects unseen
				where unseen.session_id = $1 and not (($2->'sees') ? unseen.project_key)
				offset 0)
			and not exists (
				select 1 from public.session_reached_projects reached
				where reached.session_id = $1 and not (($2->'sees') ? reached.project_key)
				offset 0)
			and case when coalesce((select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now()) ? $1, false) then
				((select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now())->$1) <@ ($2->'sees')
				and ((coalesce(($2::jsonb->>'open')::boolean, false)
						and exists (select 1 from public.session_projects_filled offset 0)
						and (jsonb_array_length((select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now())->$1) > 0
							or exists (select 1 from public.session_projects acted where acted.session_id = $1 offset 0)))
					or (not coalesce(($2::jsonb->>'open')::boolean, false) and (exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login = $2::jsonb->>'person'
				offset 0)
			and not exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login is distinct from $2::jsonb->>'person'
				offset 0))))
			else
				(coalesce(($2::jsonb->>'open')::boolean, false)
					and exists (select 1 from public.session_projects_filled offset 0)
					and exists (select 1 from public.session_owners tied where tied.session_id = $1 offset 0)
					and not exists (
						select 1 from public.session_owners tied
						join public.projects hidden on hidden.visibility = 'private' and not (($2->'sees') ? hidden.key)
						left join public.people tied_person on tied_person.email = tied.login
						where tied.session_id = $1 and /* project access: PersonSeesProjectSQL */ (hidden.owner = tied.login
		or exists (
			select 1 from public.project_access listed
			where listed.project_key = hidden.key and listed.principal_kind = 'person' and listed.principal = tied.login
			offset 0)
		or exists (
			select 1
			from public.project_access listed
			join public.access_group_members member on member.group_name = listed.principal
			join public.people full_member on full_member.email = member.person and full_member.member_kind = 'full'
			where listed.project_key = hidden.key and listed.principal_kind = 'group' and member.person = tied.login
			offset 0)
		or (hidden.visibility = 'public' and tied_person.member_kind = 'full'))
						offset 0))
				or (not coalesce(($2::jsonb->>'open')::boolean, false) and (exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login = $2::jsonb->>'person'
				offset 0)
			and not exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login is distinct from $2::jsonb->>'person'
				offset 0)) and not ($2 ? 'lists'))
			end, false)
$$;

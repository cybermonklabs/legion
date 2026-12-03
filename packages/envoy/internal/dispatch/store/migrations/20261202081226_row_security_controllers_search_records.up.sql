-- 20261202081226_row_security_controllers_search_records.up.sql — row security on
-- project_controllers (class P), search_records (class SR) and search_opened_hits (class SH)
-- (plan D4).
--
-- Class P: project_controllers (20261201015904) holds one project's Legion controller, keyed by
-- project_key, read by GET /api/v2/projects/{key}/controller and by the p0 checks of an issue
-- write in that project (api's controllerP0Select), and written by the PUT of that route. It takes
-- the project rule 20261201042900_row_security_spec_sources gives spec_sources: the key is one the
-- viewer sees (read once per statement), else dispatch_sees_project, which probes projects as its
-- owner, so the policy never reads projects under row security.
--
-- Class SR: search_records (20261130120654) holds one search: the words a viewer searched for,
-- the projects its filters named and the results it was shown, under its caller as the access log
-- names it (caller_kind, caller_id). A row is visible only to the viewer who made it, and only
-- within the projects that viewer still sees:
-- - dispatch_search_record_made_by_viewer is the viewer who made it, as workflow_nodes' rule
--   tells the viewer that made a node (dispatch_workflow_node_visible): a session's search by the
--   viewer's session, a person's (accesslog.KindUser), a personal token's (KindToken, by its
--   owner) and a broker token's that names a person (KindBrokerToken) by the viewer's person,
--   each login compared in its canonical form (dispatch_canonical_login). A caller that names no
--   person and no session - a broker token of a service (service:) or of a results run
--   (ci-results:), a service token, the shared token, an anonymous request - names no viewer, so
--   its record is held to its projects alone, as the read route's rule (api's
--   searchRecordSeenSQL) adds no caller rule for it. It reads the viewer's settings alone, so it
--   runs as its invoker.
-- - dispatch_search_record_maker_is_viewer is the strict form of that match: the viewer's session
--   for a session's search, and the viewer's person for a person's, a personal token's and a
--   broker token's that names a person, and false for a caller that names no viewer. It reads the
--   viewer's settings alone, so it runs as its invoker.
-- - dispatch_search_record_visible adds the projects, as searchRecordSeenSQL holds a reader to
--   them: each key the filters name (the kept projects and number_project) is one the viewer
--   sees, or, for an open viewer, a key that names no private project; a record whose search
--   named more projects than it kept passes only a viewer who sees every project of the
--   deployment, judged now; a record that names none belongs to no project and passes an open
--   viewer and its own maker by the strict match, so a limited member's search with no project
--   filter, the command bar's usual search, is hers to open a hit of (api's storeSearchOpenedHit),
--   while a limited member never reads a record of a caller that names no viewer. It reads
--   projects, so it runs as its owner: under row security a private project the viewer does not
--   see would read as no project, and the record of a search over it would pass.
-- The policy's USING is the three arms below, the last dispatch_search_record_visible. Its WITH
-- CHECK is the record's maker alone: a search stores its record as dispatch_app under the
-- searcher's viewer (api's insertSearchRecord, on a copy of the request's context), and a record
-- of a search over a project the searcher does not see is still the searcher's own record, which
-- the read route lists to the readers who see that project, so the check refuses no record a
-- search makes. The read route reads both tables as the owner, under searchRecordSeenSQL (api's
-- ownerReadRules), and the sweep deletes on the system pool, so neither meets the policy.
--
-- Class SH: search_opened_hits (20261130120654) holds a hit a person opened from a search, by
-- the search's id: it follows the record it names (dispatch_search_record_id_visible, which reads
-- the record by id as the owner and asks dispatch_search_record_visible, so the policy does not
-- expand search_records' policy inside its own), for USING and WITH CHECK alike. The opened-hit
-- route reads the record and writes the hit as dispatch_app under the opener's viewer (api's
-- storeSearchOpenedHit), so a hit on another viewer's record, or on a record over a project the
-- opener no longer sees, while a project is private, answers as a record no search has.
--
-- Each table gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose first two arms are the same: the statement does not run as the request role
-- (dispatch_request_role), or the viewer is open while no project is private (the R5 fast path).
-- Only dispatch_app meets the rest. The tables' owner bypasses row security, which is not forced,
-- so the migrations, the system pool and the release before this one, which run as the owner,
-- read and write every row as before, and every other role (the read login) passes the first arm.
-- The policies name no role, so they are made before dispatch_app exists
-- (20261202234111_dispatch_app_role makes it, and its grant covers the three tables, made
-- earlier). store.RowSecurityClasses names each table's class and reason, and
-- store.TestEveryTableIsClassedForRowSecurity holds them to the catalog; the four functions are
-- on store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole's list.
--
-- CREATE FUNCTION, ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each
-- alter and policy takes ACCESS EXCLUSIVE on its table for the moment it runs, bounded by the
-- runner's lock_timeout and tried again as every lock wait is, and reads no row, so the census
-- admits the migration at any table size (pgmigrate's catalog-only kinds). No row is read,
-- rewritten or refused, and the census answers 0. Rollback is an image rollback: the release
-- before this one runs as the owner and meets no policy, and calls none of the functions.

create function public.dispatch_search_record_made_by_viewer(caller_kind text, caller_id text) returns boolean
language sql stable parallel safe
as $$
	select coalesce(case
		when $1 = 'session' then $2 = public.dispatch_viewer_session()
		when $1 in ('user', 'token') then public.dispatch_canonical_login($2) = public.dispatch_viewer_person()
		when $1 = 'broker-token' then starts_with($2, 'service:') or starts_with($2, 'ci-results:')
			or public.dispatch_canonical_login($2) = public.dispatch_viewer_person()
		else true end, false)
$$;

create function public.dispatch_search_record_maker_is_viewer(caller_kind text, caller_id text) returns boolean
language sql stable parallel safe
as $$
	select coalesce(case
		when $1 = 'session' then $2 = public.dispatch_viewer_session()
		when $1 in ('user', 'token') then public.dispatch_canonical_login($2) = public.dispatch_viewer_person()
		when $1 = 'broker-token' then not (starts_with($2, 'service:') or starts_with($2, 'ci-results:'))
			and public.dispatch_canonical_login($2) = public.dispatch_viewer_person()
		else false end, false)
$$;

create function public.dispatch_search_record_visible(filters jsonb, caller_kind text, caller_id text) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce(public.dispatch_search_record_made_by_viewer($2, $3)
		and case when $1 ? 'projects' or $1 ? 'number_project'
			then not exists (
				select 1 from (
					select kept.key from jsonb_array_elements_text(coalesce($1->'projects', '[]'::jsonb)) as kept (key)
					union all select $1->>'number_project' where $1 ? 'number_project') as named (key)
				where not (named.key = any(public.dispatch_viewer_sees())
					or (public.dispatch_viewer_open() and not exists (
						select 1 from public.projects held where held.key = named.key and held.visibility = 'private'))))
			else public.dispatch_viewer_open() or public.dispatch_search_record_maker_is_viewer($2, $3) end
		and (coalesce(($1->>'project_count')::int, 0) <= jsonb_array_length(coalesce($1->'projects', '[]'::jsonb))
			or not exists (select 1 from public.projects every_project where not public.dispatch_sees_project(every_project.key))), false)
$$;

create function public.dispatch_search_record_id_visible(search_id uuid) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select exists (
		select 1 from public.search_records seen
		where seen.id = $1 and public.dispatch_search_record_visible(seen.filters, seen.caller_kind, seen.caller_id))
$$;

alter table public.project_controllers enable row level security;
create policy viewer on public.project_controllers for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (project_controllers.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(project_controllers.project_key)))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (project_controllers.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(project_controllers.project_key)));

alter table public.search_records enable row level security;
create policy viewer on public.search_records for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_search_record_visible(search_records.filters, search_records.caller_kind, search_records.caller_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_search_record_made_by_viewer(search_records.caller_kind, search_records.caller_id));

alter table public.search_opened_hits enable row level security;
create policy viewer on public.search_opened_hits for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_search_record_id_visible(search_opened_hits.search_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_search_record_id_visible(search_opened_hits.search_id));

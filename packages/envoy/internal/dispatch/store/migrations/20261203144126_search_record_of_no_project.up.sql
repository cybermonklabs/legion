-- 20261203144126_search_record_of_no_project.up.sql — a search record that names no project
-- passes, while a project is private, only its maker and a viewer who sees every project of the
-- deployment (INFRA-7328, dispatch://INFRA-7328/comment/69297690-93bf-43c6-9102-2151cfdde232).
--
-- dispatch_search_record_visible (20261202081226_row_security_controllers_search_records) gave a
-- record whose filters name no project to every open viewer and to its own maker. A search with no
-- project filter runs over every project its caller sees, private ones included, so its words and
-- the projects of its results are of those projects, and an open viewer who does not see one of
-- them read them. A record whose search named more projects than it kept is already held to a
-- viewer who sees every project of the deployment, since it cannot name the rest. The replacement
-- holds a record that names no project to that same rule, or to its maker: by the strict match
-- (dispatch_search_record_maker_is_viewer) for a caller that names a person or a session, and, for
-- a caller that names neither (the shared token, a service, a results run, an anonymous request),
-- a viewer that names neither, as every request of such a credential is, so the shared token still
-- opens a hit of its own search while a project is private, as it does with every project public
-- (api's TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller). With no project private every open viewer sees every
-- project, and the policy's fast path (an open viewer while no project is private) passes before
-- the function is called, so nothing changes there. Every other arm is the function as
-- 20261202081226 wrote it, with the same arguments, result, language, volatility, cost, security
-- definer and search_path. api's searchRecordSeenSQL, the read route's rule, says the same in Go,
-- and api's TestASearchOfNoProjectIsSeenByItsMakerAndAReaderOfEveryProject holds the route and
-- the policy, read as dispatch_app, to it.
--
-- CREATE OR REPLACE FUNCTION writes the function's row of pg_proc alone and keeps its oid, owner
-- and privileges, so search_records' policy and dispatch_search_record_id_visible, which name it,
-- read the new body from the moment the migration commits, and the census admits the migration at
-- any table size (pgmigrate's catalog-only kinds). It neither reads, rewrites nor refuses any row,
-- and the census answers 0. The release before this one reads the records as the owner, which
-- meets no policy, under its own rule, and a build of this release calls the function by the same
-- name and arguments, so rollback is an image rollback alone.

create or replace function public.dispatch_search_record_visible(filters jsonb, caller_kind text, caller_id text) returns boolean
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
			else public.dispatch_search_record_maker_is_viewer($2, $3)
				or (public.dispatch_viewer_person() is null and public.dispatch_viewer_session() is null
					and not coalesce($2 in ('session', 'user', 'token')
						or ($2 = 'broker-token' and not (starts_with($3, 'service:') or starts_with($3, 'ci-results:'))), false))
				or not exists (select 1 from public.projects every_project where not public.dispatch_sees_project(every_project.key)) end
		and (coalesce(($1->>'project_count')::int, 0) <= jsonb_array_length(coalesce($1->'projects', '[]'::jsonb))
			or not exists (select 1 from public.projects every_project where not public.dispatch_sees_project(every_project.key))), false)
$$;

-- 20261206113020_owner_lookups_document_retirements.up.sql — the owner-run event reads of the
-- artifacts and artifact_retirements shadows (form F2 of api's indexForm).
--
-- Each shadow reads its document and retirement rows under the viewer's row security, and passes
-- only the document's id and issue_key to these lookups. RetireDocument appends document.retired
-- through docs.documentAskEvent on that owner: issue_key for an issue's document, artifact_id for
-- a project document. Each lookup tests both the owner key and the document's id in the payload,
-- so it answers only what that visible document's own retirement events say of the document.
-- It needs no policy call of its own, as the F2 lookups of 20261129182417_owner_lookups do not.
--
-- The two owner conditions exclude each other: a null issue_key reads only the artifact arm.
-- Each arm has its own order and limit, and the union keeps the same order and limit above it.
-- Both levels matter: the first-retirement role read must stop at its first match through
-- events_issue_key_seq_key or events_artifact_id_seq_key, rather than collect and sort every
-- event of the owner. TestTheShadowsUseTheirIndexes holds it to at most two owner events for a
-- document whose owner holds its creation, retirement and 500 later events. Removing the outer
-- order and limit can choose a bitmap scan of events_issue_activity and read 501 events;
-- removing the arm's order and limit can read 501 or 502. The latest-retirement read keeps the
-- same owner-keyed arms, ordered by created_at, as the shadow's original read.
--
-- Each function is stable, parallel safe and rows 1, and pins search_path to pg_catalog, public,
-- naming its tables by schema. Both force a generic plan, as the per-row owner lookups of
-- 20261203222830 do. Explicit parameter casts let EXPLAIN of the body infer the same types.
-- PUBLIC execution stays read-only. The function registries review both lookups, and the viewer,
-- index and retirement regression tests keep the shadows' row-security and cut semantics.
--
-- This makes functions, reads or rewrites no existing row, and its census answers 0. It expands
-- the schema before 20261209203104_dispatch_app_role, which stays last. The preceding release
-- names neither function, so rollback is an image rollback alone.

-- The role the document held before its first retirement, null for an absent or empty role.
create function public.dispatch_artifact_first_retirement(artifact uuid, issue text)
returns table (role text)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select nullif(e.payload->>'role', '') from (
		(select seq, payload from public.events
			where issue_key = $2::text and type = 'document.retired' and payload->>'artifact_id' = $1::uuid::text
			order by seq limit 1)
		union all
		(select seq, payload from public.events
			where $2::text is null and artifact_id = $1::uuid
				and type = 'document.retired' and payload->>'artifact_id' = $1::uuid::text
			order by seq limit 1)
	) e order by e.seq limit 1
$$;

-- The newest retirement at the cut, including the version mark its payload records. With no
-- event, the shadow falls back to the first-retirement time and a null version mark.
create function public.dispatch_artifact_retirement_at(artifact uuid, issue text, cut timestamptz)
returns table (created_at timestamptz, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select e.created_at, e.payload from (
		(select created_at, payload from public.events
			where issue_key = $2::text and type = 'document.retired' and payload->>'artifact_id' = $1::uuid::text
				and created_at <= $3::timestamptz
			order by created_at desc limit 1)
		union all
		(select created_at, payload from public.events
			where $2::text is null and artifact_id = $1::uuid
				and type = 'document.retired' and payload->>'artifact_id' = $1::uuid::text
				and created_at <= $3::timestamptz
			order by created_at desc limit 1)
	) e order by e.created_at desc limit 1
$$;

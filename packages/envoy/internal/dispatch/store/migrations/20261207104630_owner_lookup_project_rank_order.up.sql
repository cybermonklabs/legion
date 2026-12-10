-- 20261207104630_owner_lookup_project_rank_order.up.sql — the present setting read of the
-- project_rank_orders shadow (form F2 of api's indexForm).
--
-- The shadow reads each project's row under the caller's row security and passes only its bare
-- text key. This lookup reads at most that project's one current setting through
-- project_rank_orders_pkey; its left lateral join keeps a missing row distinct from a null
-- setting. The existing dispatch_project_settings_at still reads the historical payload and
-- later-event flag through events_project_setting, and the shadow keeps every fallback at the cut.
-- Neither lookup supplies a project key the shadow did not read as visible. The key is already
-- text: no cast or expression of another relation's column needs F1's offset 0 barrier.
--
-- projects' own_project policy can admit its creator's project before the request's viewer lists
-- it. That does not admit its setting under project_rank_orders' policy. Keep that policy's own
-- project rule here, with its caller-role and all-public fast paths first, so moving the read as
-- owner does not widen the setting fallback. dispatch_caller_reads_every_row reads the caller's
-- role setting rather than this definer's current_user, as the reviewed owner readers do.
--
-- Like the other bounded owner readers, it is SQL, stable, parallel safe and rows 1, with
-- search_path pinned to pg_catalog, public and its table named by schema. It writes nothing.
-- The final role migration revokes PUBLIC's EXECUTE and grants dispatch_app the shadow's direct
-- call. It is reviewed in reviewedFunctionSecurity, not admitted on reviewedPublicCalls. Keeping
-- both privilege statements last preserves the later migrations' census catalog exemptions.
--
-- This adds a function, reads or rewrites no existing row, and its census answers 0.
-- It follows the setting's table and carry migrations and precedes
-- 20261210181340_dispatch_app_role, which stays last. No table lock of SHARE or stronger is
-- needed, and no lock bound changes. The preceding build names no such function, so rollback
-- is an image rollback alone.

create function public.dispatch_project_rank_order(project text)
returns table (project_key text, rank_order text)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select r.project_key, r.rank_order from public.project_rank_orders r
	where r.project_key = $1::text
		and ((select public.dispatch_caller_reads_every_row())
			or r.project_key = any((select public.dispatch_viewer_sees())::text[])
			or public.dispatch_sees_project(r.project_key))
$$;

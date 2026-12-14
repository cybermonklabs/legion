-- 20261213131500_doc_catch_up_rows.up.sql
--
-- doc_catch_up_rows(room, through) is the catch-up's read of a room's stored history past
-- through (docs.catchUpStatement): the bounds of the history - its lowest version and its head,
-- a prune's checkpoint ceiling while one stands - on every row, each row past through up to that
-- head, and whether the room holds any guarded range. It runs with one generic plan, kept for the
-- session: with the server's plan_cache_mode a session decides for itself whether to plan the
-- statement again on every call, and a planned call costs more than the read itself. The function
-- is PL/pgSQL because PL/pgSQL keeps its statement's plan for the session on every Postgres
-- Dispatch accepts, where a SQL function's statement is planned again in each transaction before
-- PostgreSQL 18. The plan reads doc_updates, doc_checkpoints and doc_guarded_ranges by
-- artifact_id, which each of them indexes, so the one plan suits every room. The release before
-- this one never calls it.
create or replace function doc_catch_up_rows(room uuid, through bigint)
returns table (low bigint, high bigint, row_version bigint, row_update bytea, guarded boolean)
language plpgsql stable
set plan_cache_mode = force_generic_plan
as $$
begin
	return query
	with bounds as (
		select coalesce(min(version), 0) as low,
		       coalesce((select ceiling from doc_checkpoints where artifact_id = room), max(version), 0) as high
		from doc_updates where artifact_id = room
	)
	select bounds.low, bounds.high, stored.version, stored.update,
	       exists (select 1 from doc_guarded_ranges g where g.artifact_id = room)
	from bounds
	left join doc_updates stored
		on stored.artifact_id = room and stored.version > through and stored.version <= bounds.high
	order by stored.version;
end
$$;

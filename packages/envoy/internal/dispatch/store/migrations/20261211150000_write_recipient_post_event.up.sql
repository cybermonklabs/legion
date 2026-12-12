-- Recover the creation event of a keyed post without scanning JSON expressions under RLS.
-- The request already read the post. This lookup reads only that post's creation events through
-- events_comment_created_id or events_message_state as owner, applies the existing event rule,
-- and returns one id alone. The caller re-reads that event by primary key under its own viewer.
-- Separate constant event types keep both partial indexes available on a generic plan.
--
-- This is an additive catalog-only migration: no table row is read or rewritten at application,
-- no existing table lock above ACCESS SHARE is needed, and the preceding build names no such
-- function. Two builds can serve together; rollback is an image rollback, leaving this function.
-- It sorts before the role migration (20261211150005_dispatch_app_role), which makes
-- dispatch_app and grants it EXECUTE on this function, as on the other direct owner lookups.
-- The catalog check holds its grants.
create function public.dispatch_post_created_event(post text, kind text)
returns table (id bigint)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select created.id from (
		select e.id, e.project_key, e.issue_key, e.artifact_id, e.type, e.payload
		from public.events e
		where $2 = 'comment.created' and e.type = 'comment.created' and e.payload->>'id' = $1
		union all
		select e.id, e.project_key, e.issue_key, e.artifact_id, e.type, e.payload
		from public.events e
		where $2 = 'message.created' and e.type = 'message.created' and e.payload->>'id' = $1
	) created
	where public.dispatch_event_row_visible(created.project_key, created.issue_key,
		created.artifact_id, created.type, created.payload)
	order by created.id desc limit 1
$$;

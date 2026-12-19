-- 20261219012102_owner_lookup_session_writes_since_person.up.sql — the walk of a session write's
-- advice count (api's sessionWritesSinceHumanQuery) as a function that runs as its owner.
--
-- Under row security the planner reads no statistics for a condition that calls a function that is
-- not leakproof, and actor->>'id' is one, so as dispatch_app the count read every write of the
-- session on the issue and sorted them, and its cap of 100 (contracts.SessionWritesSinceHumanMax)
-- bounded nothing it read. The function reads only the issue it is given, applies no rule and
-- answers ids alone, which the statement counts under row security through events_pkey.
--
-- It is declared at rows 100, so the statement over it is costed for the cap.
--
-- This makes a function, which parses its body under ACCESS SHARE on events, and reads or rewrites
-- no row. The release before counts as the owner and names no such function; rollback is an image
-- rollback, which leaves the function in place, called by nothing.

create function public.dispatch_session_writes_since_person(issue text, session text)
returns table (id bigint)
language sql stable parallel safe rows 100 security definer set search_path = pg_catalog, public, pg_temp
as $$
	select id from public.events
	where issue_key = $1 and actor->>'kind' = 'session' and actor->>'id' = $2
	  and type in ('message.created', 'comment.created', 'ask.opened')
	  and id > (
		select coalesce(max(id), 0) from public.events
		where issue_key = $1 and actor->>'kind' = 'user'
	  )
	order by id desc
	limit 100
$$;
revoke execute on function public.dispatch_session_writes_since_person(text, text) from public;
grant execute on function public.dispatch_session_writes_since_person(text, text) to dispatch_app;

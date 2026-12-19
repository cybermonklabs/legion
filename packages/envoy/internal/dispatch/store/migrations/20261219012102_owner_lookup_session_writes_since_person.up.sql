-- 20261219012102_owner_lookup_session_writes_since_person.up.sql — the walk of a session write's
-- advice count, session_writes_since_human, as a function that runs as its owner.
--
-- api's sessionWritesSinceHumanQuery, which computeWriteAdvice in internal/dispatch/api/write_advice.go
-- runs as dispatch_app, counts the ids this answers: the calling session's messages, comments and
-- asks on an issue since the issue's newest event by a person, newest first, up to 100
-- (contracts.SessionWritesSinceHumanMax). events has row security. Under it the planner neither
-- reads statistics for nor takes an index's order past a condition that calls a function that is
-- not leakproof, and actor->>'id' calls jsonb_object_field_text, which is not. So as dispatch_app
-- the read keys events_issue_session_writes (20261210003352) by the session but reads every write
-- of the session on the issue after the person's event and sorts them, and the cap no longer
-- bounds what it reads. Run as its owner, which row security does not hold, the read walks both
-- indexes as 20261210003351 and 20261210003352 describe: one walk back through
-- events_issue_person_events for the person's newest event on the issue, and one walk back from
-- the session's newest write through events_issue_session_writes that stops after the cap's live
-- writes.
--
-- The statement gives it the key of the issue the write reads and the caller's own session id.
-- Every event it reads is an event of that issue: it applies no rule of its own and answers ids
-- alone, which the statement counts under row security through events_pkey, so an event it answers
-- that the viewer does not read stays out of the count.
--
-- Its body writes the predicates and the cap of the read word for word, the type list in
-- sessionWriteTypes's order among them, so the planner proves each index's predicate under the
-- generic plan a cached plan settles on as well as under a plan made for the values; a change of
-- that list needs a new index whose predicate holds the new list.
--
-- It is SQL, stable and parallel safe, with search_path pinned to pg_catalog, public and its table
-- named by schema, and it writes nothing. It is declared at rows 100, the cap, so the statement over
-- it is costed for the ids it answers rather than the thousand a set-returning function is taken to
-- answer. It runs as its owner, past every policy, so EXECUTE on it is revoked from PUBLIC, which the
-- read login is part of, and granted to dispatch_app alone
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). api.TestSessionWritesSinceHumanReadsThroughItsIndexes
-- and api.TestWriteAdviceStaysBoundedOnLongIssueHistory hold it to its indexes.
--
-- This makes a function and sets who may run it. It reads, rewrites and refuses no row. Making the
-- function parses its body, which takes ACCESS SHARE on events, and it takes no lock above that on a
-- table that exists. The release before this one names no such function and counts as the owner, so
-- it reads as it did; rollback is an image rollback, which leaves the function in place, called by
-- nothing.

create function public.dispatch_session_writes_since_person(issue text, session text)
returns table (id bigint)
language sql stable parallel safe rows 100 security definer set search_path = pg_catalog, public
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

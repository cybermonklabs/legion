-- 20261210105051_owner_lookup_session_writes_since_person.up.sql — the owner lookup of a session
-- write's advice count, session_writes_since_human (api's sessionWritesSinceHumanQuery, which
-- computeWriteAdvice in internal/dispatch/api/write_advice.go runs), an owner lookup by a visible
-- key (indexFormOwnerLookup in api's rls_index_reads_test.go).
--
-- It answers the ids of the calling session's messages, comments and asks on an issue since the
-- issue's newest event by a person, newest first, up to 100 (contracts.SessionWritesSinceHumanMax).
-- Under row security PostgreSQL uses no index for a condition that calls a function that is not
-- leakproof on a table with a policy. actor->>'id' calls jsonb_object_field_text, so under
-- dispatch_app the read keys events_issue_session_writes (20261210003352) by issue_key alone, in
-- the order of the session's id and then the event's: it takes every session's writes on the issue
-- after the person's event and sorts them, and the cap no longer bounds what it reads. Run as its
-- owner, which row security does not meet, the read walks both indexes as 20261210003351 and
-- 20261210003352 describe: the person's newest event on the issue, one walk back through
-- events_issue_person_events, and the session's writes after it, one walk back from the newest
-- through events_issue_session_writes that stops after the cap's live writes.
--
-- The statement gives it the key of the issue the write read under row security and the caller's
-- own session id. Every event it reads is an event of that issue: it applies no rule of its own and
-- answers ids alone, which the statement counts under row security through events_pkey, so an
-- event it answers that the viewer does not read stays out of the count.
--
-- Its body writes the predicates and the cap of the read it replaces word for word, the type list
-- in sessionWriteTypes's order among them, so the planner proves each index's predicate under the
-- generic plan a cached plan settles on as well as under a plan made for the values; a change of
-- that list needs a new index whose predicate holds the new list.
--
-- Like the other owner lookups it is SQL, stable and parallel safe, with search_path pinned to
-- pg_catalog, public and its table named by schema, and it writes nothing. It is declared at rows
-- 100, the cap, so the statement over it is costed for the ids it answers rather than the thousand
-- a set-returning function is taken to answer. PUBLIC keeps its EXECUTE, as on the 37 owner
-- lookups of 20261129182417_owner_lookups, by the rule of store's reviewedPublicCalls, which lists
-- it and them as readsOnly: a function that runs as its owner keeps that grant when it writes no
-- table (it is stable, so Postgres runs its statement read-only) and answers nothing the read
-- login cannot read itself, and the read login reads every row of events through each policy's
-- first arm. dispatch_project_rank_order (20261207104630) loses it because that migration chose to
-- have it reviewed in reviewedFunctionSecurity rather than admitted on reviewedPublicCalls, not by
-- a rule this lookup breaks. The final role migration grants dispatch_app EXECUTE on it.
-- store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole and
-- store.TestEveryOwnerRunFunctionThatPublicMayCallWritesNoTable hold how it runs, and
-- api.TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole and
-- api.TestSessionWritesSinceHumanReadsThroughItsIndexes hold it to its indexes.
--
-- This adds a function, reads or rewrites no existing row, and its census answers 0. It takes no
-- lock above ACCESS SHARE on a table that exists. It sorts after 20261210003352 and before
-- 20261210181340_dispatch_app_role, which stays last. The release before this one names no such
-- function, so rollback is an image rollback alone.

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

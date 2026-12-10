-- 20261207104620_owner_candidates_session_failed_deliveries.up.sql — the owner-run candidate
-- reads of the failed message deliveries a session reported (form F3 of api's indexForm), for the index
-- main adds for them, events_session_failed_message_deliveries (20261203222218).
--
-- A session answers read that asks for command outcomes (sessionanswers' commandQuery and
-- commandCutQuery) also lists the accepted commands whose attempt failed. It finds them through
-- the message.delivery events that the session wrote with the state failed, since an hour before
-- the window's start (sessionanswers' failedReceiptEvents). The index keys those events by the
-- actor's id and created_at, and its predicate tests the actor's kind, the type and the payload's
-- state. The ->> of the key and of the predicate is jsonb_object_field_text, which is not
-- leakproof. So under row security the request role reads no index condition for the session,
-- and reads the failed deliveries of every session. The session is a key that no row the viewer
-- read gives. So each function reads the index as its owner, by the session and the window's
-- start, applies events' own policy to each row, in the policy's order (the fast path by
-- dispatch_caller_reads_every_row, then dispatch_event_row_visible), and answers the ids of the
-- events it passes alone, as dispatch_person_words_to does (20261129015910). The statement reads
-- each event it answers by its id under row security.
--
-- Each names the predicate of the index in its condition, word for word, so the planner proves
-- it.
--
--   dispatch_session_failed_deliveries         the failed deliveries a session reported since a
--                                              time: the read at the present.
--   dispatch_session_failed_deliveries_at_cut  the same events created by a cut too: the read at
--                                              a past time. Its events shadow bounds the
--                                              statement's own read of events by the cut. The
--                                              function reads public.events, which no shadow
--                                              replaces, so it takes the cut as the upper bound
--                                              of its index read. It is a function of its own,
--                                              as dispatch_person_words_to_at_cut is, so the
--                                              body of the present read takes no upper bound.
--
-- Each is stable, so it reads its caller's snapshot, and pins search_path to pg_catalog, public,
-- naming its table by its schema. Each calls a rule, so neither is parallel safe. Each is declared
-- at rows 10: a session reports few failed deliveries in a window.
-- store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how each runs, and
-- store.TestEveryOwnerRunFunctionThatPublicMayCallWritesNoTable that each writes no table.
-- api.TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole holds each to its index, and
-- sessionanswers.TestTheAnswersReadReadsOnlyTheSessionsWindowThroughItsIndex holds the read at
-- the present to one scan of the session's window.
--
-- This makes functions. It neither reads, rewrites nor refuses any row, and the census answers 0.
-- It names no role, so it comes before 20261209203104_dispatch_app_role, which stays last. The
-- release before this one names neither function, and rollback is an image rollback alone.

-- The failed message deliveries the session reported since a time, each event passing events'
-- policy (events_session_failed_message_deliveries).
create function public.dispatch_session_failed_deliveries(session text, since timestamptz)
returns table (id bigint)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select e.id from public.events e
	where e.actor->>'kind' = 'session' and e.actor->>'id' = $1
		and e.created_at >= $2
		and e.type = 'message.delivery' and e.payload->>'state' = 'failed'
		and ((select public.dispatch_caller_reads_every_row())
			or public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload))
$$;

-- The failed message deliveries the session reported since a time and by a cut, each event
-- passing events' policy (events_session_failed_message_deliveries).
create function public.dispatch_session_failed_deliveries_at_cut(session text, since timestamptz, cut timestamptz)
returns table (id bigint)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select e.id from public.events e
	where e.actor->>'kind' = 'session' and e.actor->>'id' = $1
		and e.created_at >= $2 and e.created_at <= $3
		and e.type = 'message.delivery' and e.payload->>'state' = 'failed'
		and ((select public.dispatch_caller_reads_every_row())
			or public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload))
$$;

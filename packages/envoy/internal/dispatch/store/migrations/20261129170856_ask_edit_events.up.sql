-- 20261129170856_ask_edit_events.up.sql — the ask node's last edit keeps events_ask_payload_id
-- under row security (plan D6, group D, form F2, INFRA-6168).
--
-- refs.loadAskNodes (refs/graph.go) names, for each ask it resolves, the editor its latest
-- ask.edited event names: a read of events by the ask's id in the event's payload, `payload->>'id'`,
-- which events_ask_payload_id keys (migration 0030). jsonb_object_field_text (->>) is not
-- leakproof, so under row security PostgreSQL uses no index for that condition: the request role
-- read events_ask_payload_id whole, by its predicate alone, once for each ask it resolved, and tested
-- the payload after the policy (refs TestTheReferencesReadReadsOnlyTheIssuesOwnLinks, count three).
--
-- dispatch_ask_edit_events is that read's owner lookup: the ids of the ask.edited events of the
-- ask whose id is ask, read as its owner through events_ask_payload_id. Its caller passes only the
-- id of an ask it read under row security, so the function applies no rule of its own; the caller
-- reads each event it answers by events' primary key under row security, so an event events'
-- policy hides is no row of it.
--
-- It is stable, so it reads its caller's snapshot, and pins search_path to pg_catalog, public,
-- naming its table by its schema, so a caller's search_path cannot hand it another table. It calls
-- no rule, so it is parallel safe. It is declared at rows 10, as the owner lookups of
-- 20261129015910 are: the planner reads no estimate through a function, and its default of 1000
-- rows would cost the read above it as a read of a thousand edits of one ask.
-- store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how it runs, and
-- api.TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole holds it to its index.

create function public.dispatch_ask_edit_events(ask text) returns table (id bigint)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
as $$
	select e.id from public.events e
	where e.type = 'ask.edited' and e.payload->>'id' = $1
$$;

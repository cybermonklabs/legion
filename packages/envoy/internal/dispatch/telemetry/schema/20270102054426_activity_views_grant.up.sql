-- The fourteen views below are the transcript store's, and this set does not define them: their
-- names, with the parameters and columns the store records, are the store's contract with Dispatch's
-- activity reads. They give a public session's loads, batches, resets, invalidations, issue links,
-- message facts, tool calls, skill offers and state sets, and the interval cuts and epochs those are
-- built under.
--
-- This migration grants SELECT on those fourteen objects alone, to legion_dispatch_reader, whose read
-- limits each read stays within; legion_reader reads none of them. It grants nothing on the store's
-- views of transcript content, nor on the helper views the activity views read as their definer.
-- A GRANT names an object and does not require it to exist yet, so the grant can apply before the
-- store makes the views, and takes effect once they exist. One statement names them all: each
-- statement ON CLUSTER is a round through the distributed DDL queue (20261217065554_events_store says
-- why each runs ON CLUSTER events).
--
-- Every statement can run again over what it made: a GRANT.
GRANT ON CLUSTER events SELECT ON events.activity_loads_public,
    SELECT ON events.activity_load_starts_public,
    SELECT ON events.activity_host_invalidations_public,
    SELECT ON events.activity_sessions_public,
    SELECT ON events.activity_session_batches_public,
    SELECT ON events.activity_session_resets_public,
    SELECT ON events.activity_session_invalidations_public,
    SELECT ON events.activity_issue_links_public,
    SELECT ON events.activity_message_facts_public,
    SELECT ON events.activity_tool_calls_public,
    SELECT ON events.activity_skill_offers_public,
    SELECT ON events.activity_state_sets_public,
    SELECT ON events.activity_interval_cuts_public,
    SELECT ON events.activity_interval_epochs_public TO legion_dispatch_reader;

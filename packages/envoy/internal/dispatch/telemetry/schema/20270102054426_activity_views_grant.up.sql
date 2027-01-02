-- The two views below are the store's, and this set does not define them: their names, with the
-- parameters and columns the store records, are the store's contract with Dispatch's activity reads.
-- They give the spans of public sessions in a window, and per issue the sessions and agents with spans.
--
-- This migration grants SELECT on those two objects alone, to legion_dispatch_reader, whose read
-- limits each read stays within; legion_reader reads neither. It grants nothing on the helper views
-- the activity views read as their definer. A GRANT names an object and does not require it to exist
-- yet, so the grant can apply before the store makes the views, and takes effect once they exist. One
-- statement names both: each statement ON CLUSTER is a round through the distributed DDL queue
-- (20261217065554_events_store says why each runs ON CLUSTER events).
--
-- Every statement can run again over what it made: a GRANT.
GRANT ON CLUSTER events SELECT ON events.activity_spans_public,
    SELECT ON events.activity_issue_spans_public TO legion_dispatch_reader;

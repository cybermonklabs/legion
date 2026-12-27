-- events.experiment_session_ties_public and events.experiment_session_hours_public are views of
-- the transcript store's, and this set does not define them: the two names, with the parameters
-- and columns REFERENCE.md records, are the store's contract with Dispatch.
--
-- This migration grants SELECT on those two objects alone, to legion_dispatch_reader, whose read
-- limits each read stays within; legion_reader reads neither. A GRANT names an object and does not
-- require it to exist yet, so the grant can apply before the store makes the views, and takes
-- effect once they exist. One statement names both: each statement ON CLUSTER is a round through
-- the distributed DDL queue (20261217065554_events_store says why each runs ON CLUSTER events).
--
-- Every statement can run again over what it made: a GRANT.
GRANT ON CLUSTER events SELECT ON events.experiment_session_ties_public,
    SELECT ON events.experiment_session_hours_public TO legion_dispatch_reader;

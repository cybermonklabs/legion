-- 20270102090001_drop_event_delivery_rollout.up.sql: nothing asks any more whether the old delivery columns of events
-- are written. It is a file of its own, because a migration that holds up the reads of events locks no second table.
--
-- No .down.sql: the release that last read the table runs without it, and no release at or above the rollback floor
-- writes the columns that it was about.
set local lock_timeout = '1s';

-- legion-envoy-v102.0.0 stopped using event_delivery_rollout.
-- squawk-ignore ban-drop-table
drop table public.event_delivery_rollout;

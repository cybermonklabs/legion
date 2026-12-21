-- pgmigrate:non-transactional
-- 20261221123000_events_open_removal_requests.up.sql
--
-- Serves the open-removal read of the maintenance sweep's pending-removal step (api's
-- openRemovalRequests): every subscription.remove_requested that no ending event answers, the
-- records an older build committed among them, read with no scan of events. The read names the
-- type, which implies the predicate, so the planner reads the requests through this index alone and
-- answers each with the index of the events that name a request (20261221123001), and joins
-- subscription_removal_attempts to them for the order of their last attempts.
--
-- The size of the index was not measured on production. cmd/dispatch-seed writes no subscription
-- event at --scale 1, so on its database the index holds no entry, one 8 kB page. Each removal
-- request adds one entry, and the outbox's publish update a second for the event's new row version
-- until vacuum removes the dead one.
--
-- Built concurrently outside the runner's transaction. The build takes SHARE UPDATE EXCLUSIVE, which
-- holds off no ordinary read or write of events. A failed build leaves an INVALID index of this name,
-- which the runner drops with DROP INDEX CONCURRENTLY and builds again on the next attempt; the read
-- stays correct until then, and slower.
create index concurrently if not exists events_open_removal_requests
    on events (id)
    where type = 'subscription.remove_requested';

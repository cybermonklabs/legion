-- pgmigrate:non-transactional
-- 20261221123001_events_removal_request_answers.up.sql
--
-- Serves every read of the events that name a follow removal's subscription.remove_requested by
-- its payload's request_event_id: the open-removal read of the maintenance sweep's pending-removal
-- step (api's openRemovalRequests) and a removal's own reads (api's pendingSubscriptionRemoval,
-- completeSubscriptionRemoval and the legacy part's read of subscription.remove_legacy_done), each of
-- which asks whether subscription.removed or subscription.remove_refused answers a request, or
-- whether subscription.remove_legacy_done names it. Each read names its types among these three, so
-- its condition implies the predicate, and it finds the events of one request by an equality on the
-- key, never by a scan of events.
--
-- The size of the index was not measured on production. cmd/dispatch-seed writes no subscription
-- event at --scale 1, so on its database the index holds no entry, one 8 kB page. Each event of the
-- three types adds one entry, and the outbox's publish update of a subscription.removed a second
-- until vacuum removes the dead row version; the other two are settled at their insert.
--
-- Built concurrently outside the runner's transaction. The build takes SHARE UPDATE EXCLUSIVE, which
-- holds off no ordinary read or write of events. A failed build leaves an INVALID index of this name,
-- which the runner drops with DROP INDEX CONCURRENTLY and builds again on the next attempt; the reads
-- stay correct until then, and slower.
create index concurrently if not exists events_removal_request_answers
    on events (((payload ->> 'request_event_id')::bigint))
    where type in ('subscription.removed', 'subscription.remove_refused', 'subscription.remove_legacy_done');

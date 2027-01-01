-- pgmigrate:non-transactional
-- 20270101224715_events_issue_uuid_session_times.up.sql
--
-- The index behind the timeline's outside writes (api/issues/timeline_outside_writes.go): for each pair of an issue and a
-- session that wrote on it, the times of that session's events on that issue. The read repeats the index's pattern of a
-- session id, so the planner can use it; an actor whose id is no session id, such as Legion's daemon, is not in it.
--
-- events is larger than the step's bound, so the background job builds it (store/background-index-builds.md). Until then
-- the read finds each pair's events through events_session_actor_created_at_idx and the issue's events. On a history of
-- 4.5 million events with 500,000 on one tree, that took 0.88 s, and 4 of 9 timeline reads ran out of their second: their
-- outside writes were null and signs_incomplete true. With the index the read took 29 ms. The build took 14 s there and
-- waits for no ordinary read or write.
create index concurrently if not exists events_issue_uuid_session_times
    on public.events (issue_key, (actor->>'id'), created_at)
    where actor->>'kind' = 'session'
      and actor->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';

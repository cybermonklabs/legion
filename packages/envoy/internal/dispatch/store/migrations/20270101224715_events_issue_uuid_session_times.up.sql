-- pgmigrate:non-transactional
-- 20270101224715_events_issue_uuid_session_times.up.sql
--
-- The index behind the timeline's outside writes (api/issues/timeline_outside_writes.go): for each pair of an issue and a
-- session that wrote on it, the times of that session's events on that issue. The read repeats the index's pattern of a
-- session id, so the planner can use it; an actor whose id is no session id, such as Legion's daemon, is not in it.
--
-- events is larger than the step's bound, so the background job builds it (store/background-index-builds.md). Until then
-- the read reads each pair's events through events_session_actor_created_at_idx, every issue of the session, and keeps
-- within the timeline's one-second budget on the measured history, or marks the timeline's signs as incomplete. A
-- concurrent build waits for no ordinary read or write.
create index concurrently if not exists events_issue_uuid_session_times
    on public.events (issue_key, (actor->>'id'), created_at)
    where actor->>'kind' = 'session'
      and actor->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';

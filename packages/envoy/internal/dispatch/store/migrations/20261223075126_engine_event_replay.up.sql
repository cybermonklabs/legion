-- pgmigrate:non-transactional
-- Serve each project's replay after its last processed sequence without scanning the ordinary event log.
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS engine_events_replay ON engine_events (project, event_seq);

-- pgmigrate:non-transactional
-- Serve each project's replay after its last processed sequence without scanning the ordinary event log.
CREATE INDEX CONCURRENTLY IF NOT EXISTS events_engine_replay ON events (engine_project, event_seq)
WHERE event_seq IS NOT NULL;

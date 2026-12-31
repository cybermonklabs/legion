-- pgmigrate:non-transactional
-- replaces: 20261125131000_events_person_words_destinations.up.sql sha256:dcc22fed49a2e1a1c3d3459aada0e07e4d37b70426963011daddb0e8ff96676e
-- replaces: 20261125131000_events_person_words_destinations.up.sql sha256:6eff676bcc9089b4b43db525ecafe805bdce03ec46a995ef4c7de78c126e96f1
-- replaces: 20261125131000_events_person_words_destinations.up.sql sha256:e8b45bc3cf82e53ea53a9b0c8ecda6e1ccb8f7bd8d0fdc7a839dacbba628858c
-- GET /api/v1/agents/{session_id}/answers (sessionanswers.List) finds the events a person wrote to
-- one session within its window through this index on a database of production's size and shape.
create index concurrently if not exists events_person_words_destinations on events using gin (published_destinations, created_at) with (fastupdate = off) where actor->>'kind' = 'user' and type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved');

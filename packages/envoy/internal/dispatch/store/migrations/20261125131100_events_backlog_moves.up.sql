-- pgmigrate:non-transactional
-- replaces: 20261125131100_events_backlog_moves.up.sql sha256:abdbc77a89c50fbb26839c0eec279f53d7e85d4d7cf181351a3299bec281cb67
-- replaces: 20261125131100_events_backlog_moves.up.sql sha256:64fa7da6bfd7021fe36180709eb2ce8cade883c95b8d1f365d2b927f072665ed
-- replaces: 20261125131100_events_backlog_moves.up.sql sha256:602e8cc2965367bc7226fc9842cefd47aae644232a66d8300ae53741276452dc
create index concurrently if not exists events_backlog_moves on events (issue_key, seq) where type = 'issue.updated' and payload->'changed' @> '"status"'::jsonb and payload->>'status' in ('icebox', 'backlog');

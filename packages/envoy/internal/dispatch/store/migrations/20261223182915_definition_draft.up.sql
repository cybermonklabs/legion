-- Older processes omit these nullable columns. Rows with no attempt are
-- synchronous definitions from an older process, not runs to recover.
set local lock_timeout = '2s';

alter table definitions
  add column draft jsonb,
  add column first_text_at timestamptz,
  add column heartbeat_at timestamptz,
  add column attempts smallint;

create index definitions_pending_heartbeat on definitions (heartbeat_at)
  where attempts is not null and finished_at is null;

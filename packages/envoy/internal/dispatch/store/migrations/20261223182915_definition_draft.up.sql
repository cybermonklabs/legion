-- Older processes omit these nullable columns. Rows with no attempt are
-- synchronous definitions from an older process, not runs to recover.
set local lock_timeout = '2s';

alter table definitions
  add column draft jsonb,
  add column first_text_at timestamptz,
  add column heartbeat_at timestamptz,
  add column attempts smallint,
  add column side_question_claimed_at timestamptz;

create index definitions_pending_heartbeat on definitions (heartbeat_at)
  where attempts is not null and finished_at is null;

-- Both owed questions and abandoned send claims are eligible for the sweep.
drop index definitions_question_owed;
create index definitions_question_owed on definitions (created_at)
  where question_owed or side_question_claimed_at is not null;

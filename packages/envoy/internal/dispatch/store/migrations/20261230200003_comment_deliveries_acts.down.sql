-- The rollback an operator runs by hand. Dropping the columns drops the checks that name them and
-- each take, withdrawal, command outcome and queue mark a release-1 write recorded on a comment's
-- attempt.
-- Run it after those of 20261230200106 and 20261230200104: their functions name the columns, so while
-- their triggers stand, each write that fires one fails.
-- It also deletes the version row of 20261230200120, which lets dispatch_reader read the columns,
-- so the next upgrade grants that again.
alter table comment_deliveries
  drop column queues_unknown_session,
  drop column command_outcome_at,
  drop column command_outcome,
  drop column withdrawn_at,
  drop column connected_only,
  drop column urgency,
  drop column accepted_as,
  drop column accepted_at;
delete from public.schema_migrations where version in (20261230200003, 20261230200120);

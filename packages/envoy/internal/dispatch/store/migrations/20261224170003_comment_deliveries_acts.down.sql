-- The rollback an operator runs by hand. Dropping the columns drops the checks that name them and
-- each take, withdrawal, command outcome and queue mark a release-1 write recorded on a comment's
-- attempt.
alter table comment_deliveries
  drop column queues_unknown_session,
  drop column command_outcome_at,
  drop column command_outcome,
  drop column withdrawn_at,
  drop column connected_only,
  drop column urgency,
  drop column accepted_as,
  drop column accepted_at;

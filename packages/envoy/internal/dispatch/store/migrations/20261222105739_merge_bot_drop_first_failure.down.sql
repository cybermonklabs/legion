-- Run with Dispatch stopped before starting a release that uses first_failure.
-- The old reader accepts NULL for unknown timestamps. The removed values are not restored.
do $$
begin
  alter table merge_bot_stagings add column first_failure jsonb;
  delete from schema_migrations where version = 20261222105739;
end $$;

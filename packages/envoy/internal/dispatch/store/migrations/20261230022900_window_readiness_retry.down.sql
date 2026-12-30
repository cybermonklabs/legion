-- A server of the release that reads these columns fails without them, so run this only once none is
-- left. A repair that then runs asks GitHub again without a wait.
begin;

alter table public.pull_request_window_facts
  drop column if exists readiness_retry_at,
  drop column if exists readiness_retries;

delete from schema_migrations where version = 20261230022900;

commit;

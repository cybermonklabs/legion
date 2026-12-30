-- A server of the release that uses these tables logs a WARN for each use without them and asks GitHub
-- as the release before did. The rows are copies of what GitHub holds, so nothing is lost.
begin;

drop table if exists public.merge_bot_own_ci_attempts;
drop table if exists public.merge_bot_own_ci_lists;

delete from schema_migrations where version = 20261230083100;

commit;

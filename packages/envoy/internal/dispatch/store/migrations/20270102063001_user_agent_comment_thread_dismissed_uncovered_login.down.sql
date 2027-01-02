-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its own.
-- The background job of a process whose roles include `worker` builds it again while the release it
-- runs still declares it.
drop index concurrently if exists user_agent_comment_thread_dismissed_uncovered_login;

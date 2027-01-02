-- The rollback an operator runs by hand: a session's reply then leaves its direct conversation
-- dismissed.
drop trigger user_agent_comment_thread_dismissed_clear on comments;
drop function user_agent_comment_thread_dismissed_clear();
delete from public.schema_migrations where version = 20261230200007;

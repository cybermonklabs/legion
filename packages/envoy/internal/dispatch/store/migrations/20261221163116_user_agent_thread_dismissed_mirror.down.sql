-- The rollback an operator runs by hand: a dismissal of a moved direct thread no longer reaches the
-- comment side.
drop trigger user_agent_thread_dismissed_mirror on user_agent_thread_dismissed;
drop function user_agent_thread_dismissed_mirror();

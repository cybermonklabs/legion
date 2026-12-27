-- The rollback an operator runs by hand: a dismissal of a moved direct thread on the comment side no
-- longer reaches the message side.
drop trigger user_agent_comment_thread_dismissed_mirror on user_agent_comment_thread_dismissed;
drop function user_agent_comment_thread_dismissed_mirror();

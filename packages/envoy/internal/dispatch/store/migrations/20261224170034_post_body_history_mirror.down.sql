-- The rollback an operator runs by hand: a moved post's kept bodies are no longer kept on its other
-- side.
drop trigger post_body_history_mirror on post_body_history;
drop function post_body_history_mirror();

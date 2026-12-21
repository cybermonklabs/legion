-- The rollback an operator runs by hand: a write of a message no longer reaches its comment.
drop trigger messages_mirror on messages;
drop function messages_mirror();

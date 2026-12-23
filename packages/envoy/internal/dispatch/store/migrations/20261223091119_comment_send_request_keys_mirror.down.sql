-- The rollback an operator runs by hand: a moved post's Send request key on the comment side no
-- longer reaches its message.
drop trigger comment_send_request_keys_mirror on comment_send_request_keys;
drop function comment_send_request_keys_mirror();

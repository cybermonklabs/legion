-- The rollback an operator runs by hand: a message's Send request key no longer reaches its comment.
drop trigger message_send_request_keys_mirror on message_send_request_keys;
drop function message_send_request_keys_mirror();

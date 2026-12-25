-- The rollback an operator runs by hand: it drops each direct post's request key, after which a
-- repeat of a keyed send stores the post again.
drop table comment_send_request_keys;

-- The rollback an operator runs by hand: a keyed message write's recovery point no longer names the
-- post's comment.
drop trigger request_keys_mirror on request_keys;
drop function request_keys_mirror();

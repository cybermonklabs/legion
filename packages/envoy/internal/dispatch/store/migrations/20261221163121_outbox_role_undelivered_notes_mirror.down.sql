-- The rollback an operator runs by hand: a posted role-undelivered note is no longer named on both of
-- its columns.
drop trigger outbox_role_undelivered_notes_mirror on outbox_role_undelivered_notes;
drop function outbox_role_undelivered_notes_mirror();

-- 20261231034229_merge_bot_tell_attempts.down.sql
--
-- The rollback an operator runs by hand: the table. Run it only against a build that does not
-- write it.
drop table merge_bot_tell_attempts;

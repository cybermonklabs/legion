-- 20270102102640_merge_bot_stagings_build_history.down.sql
--
-- The rollback an operator runs by hand: the two columns. A staging whose build left members out
-- then holds only the members of its commit, and its departures no staged rank. Run it only
-- against a build that does not read the columns.
alter table merge_bot_stagings drop column built_at, drop column started_members;

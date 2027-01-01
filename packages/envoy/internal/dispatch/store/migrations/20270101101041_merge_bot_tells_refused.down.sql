-- 20270101101041_merge_bot_tells_refused.down.sql
--
-- The rollback an operator runs by hand: the column, and with it the words of each refused comment.
-- The staging's page then shows a refused notice as told. Run it only against a build that does not
-- read the column.
alter table public.merge_bot_tells drop column refused;

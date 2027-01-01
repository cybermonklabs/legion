-- 20270101101042_merge_bot_merges_notices.down.sql
--
-- The rollback an operator runs by hand: the columns. An untold merge notice then tells its staged
-- claim, and the words of each refused merge notice are gone. Run it only against a build that does
-- not read the columns.
alter table public.merge_bot_merges drop column notice_issues, drop column refused_notices;

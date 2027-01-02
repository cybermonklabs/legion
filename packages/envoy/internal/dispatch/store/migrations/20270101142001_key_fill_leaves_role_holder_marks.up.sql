-- 20270101142001_key_fill_leaves_role_holder_marks.up.sql
--
-- The key fill walks project_role_holder_marks no more. 20270101142003 drops the table. This file comes first, because it
-- does not lock it.
--
-- The row of key_fills stays, as ended: a server of an earlier release adds a missing one again at each start, and the fill
-- would then never count as done. It gets both times, because the fill of an earlier release passes over a step at once only
-- where the row has both. With done_at alone its first try misses the table, and a server that ends in the pause before
-- the next try leaves the fill stopped.
select 1;

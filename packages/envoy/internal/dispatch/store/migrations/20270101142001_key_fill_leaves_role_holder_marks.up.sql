-- 20270101142001_key_fill_leaves_role_holder_marks.up.sql
--
-- The key fill walks project_role_holder_marks no more. 20270101142003 drops the table. This file comes first, because it
-- does not lock it.
--
-- The row of key_fills stays, as ended: a server of an earlier release adds a missing one again at each start, and the fill
-- would then never count as done.
insert into public.key_fills (table_name, done_at)
  values ('project_role_holder_marks', now())
  on conflict (table_name) do update set done_at = excluded.done_at where key_fills.done_at is null;

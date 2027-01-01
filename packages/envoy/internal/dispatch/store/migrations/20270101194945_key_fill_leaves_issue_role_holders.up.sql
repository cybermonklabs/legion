-- 20270101194945_key_fill_leaves_issue_role_holders.up.sql
--
-- The key fill walks issue_role_holders no more. The next file drops the table. This file comes first, because it locks no
-- table.
--
-- The row of key_fills stays, as ended: a server of an earlier release adds a missing one again at each start, and the fill
-- would then never count as done.
insert into public.key_fills (table_name, done_at) values ('issue_role_holders', now())
  on conflict (table_name) do update set done_at = excluded.done_at where key_fills.done_at is null;

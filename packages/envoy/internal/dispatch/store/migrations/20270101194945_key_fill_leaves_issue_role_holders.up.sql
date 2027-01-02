-- 20270101194945_key_fill_leaves_issue_role_holders.up.sql
--
-- The key fill walks issue_role_holders no more. The next file drops the table. This file comes first, because it locks no
-- table.
--
-- The row of key_fills stays, as ended: a server of an earlier release adds a missing one again at each start, and the fill
-- would then never count as done. It gets both times, because the fill of an earlier release passes over a step at once only
-- where the row has both. With done_at alone its first try misses the table, and a server that ends in the pause before
-- the next try leaves the fill stopped.
insert into public.key_fills as fill (table_name, started_at, done_at)
  values ('issue_role_holders', now(), now())
  on conflict (table_name) do update
    set started_at = coalesce(fill.started_at, excluded.started_at), done_at = coalesce(fill.done_at, excluded.done_at);

-- 20270102043000_issue_links_key_fill_ended.up.sql: the key fill passes issue_links by.
--
-- A later release drops the table, since stated_links holds its links (20270102043001 and 20270102043002). The fill walks
-- tables by their names, so a fill that still had this table before it would stop that release. Servers of the release
-- before know the table as a step of their fill and pass over one that has ended; this release no longer lists it.
--
-- started_at stays as it is: where it is null, the fill of this table never began, and the stamp of a row reads that.
--
-- It writes one row and locks no table.
insert into public.key_fills (table_name, done_at) values ('issue_links', now())
on conflict (table_name) do update set done_at = coalesce(key_fills.done_at, excluded.done_at);

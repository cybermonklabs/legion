-- 20270102150000_read_replies_leave_the_key_fill.up.sql: the key fill walks no more, and no other table passes its keys on to: user_agent_reply_read.
-- A later release drops each of them. This file locks no table.
--
-- Their own triggers stay: a row that a server of the release before writes gets its keys with the write.
--
-- The rows of key_fills stay, as ended. A server of an earlier release adds a missing one again at each start, and passes
-- over a step without work only where its row has both times.
insert into public.key_fills as fill (table_name, started_at, done_at, unsourced) values ('user_agent_reply_read', now(), now(), 0)
		on conflict (table_name) do update set started_at = coalesce(fill.started_at, now()), done_at = coalesce(fill.done_at, now()),
			next_block = 0, stale = 0, unsourced = 0;

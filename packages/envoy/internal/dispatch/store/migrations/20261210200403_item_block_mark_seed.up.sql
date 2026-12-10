-- 20261210200403_item_block_mark_seed.up.sql
-- Owes a block index by this build's split to every comment and message already stored whose body
-- starts with U+FEFF, read with the two triggers' test: a build that gives the mark to the first
-- block indexed each of them, and no other queue brings this build to it (20261210200400).
-- Those triggers are live by now, so a write that lands while this runs is owed by its trigger,
-- and a row a trigger already wrote keeps its enqueued_at.
-- Reads comments and messages (ACCESS SHARE), each once, and writes only item_block_mark_owed
-- (0126's precedent). A write of an item this has owed waits until it commits, since that write's
-- trigger meets the key this inserted and has not committed, and a writer of two such items in the
-- reverse of this order can deadlock with it (40P01), which the runner does not retry.
insert into item_block_mark_owed (kind, id)
select 'comment', id from comments where substr(body, 1, 1) = U&'\FEFF'
union all
select 'message', id from messages where substr(body, 1, 1) = U&'\FEFF'
on conflict (kind, id) do nothing;

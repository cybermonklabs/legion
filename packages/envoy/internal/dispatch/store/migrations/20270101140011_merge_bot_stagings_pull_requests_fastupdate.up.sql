-- The key fill writes each row of merge_bot_stagings. With fastupdate on, new entries of the index wait in a queue, and the write that
-- takes the queue past gin_pending_list_limit moves all of it into the index before it returns, for longer than a
-- transaction of the fill may take. What the queue holds now stays readable, and the next vacuum empties it.
--
-- The setting takes ACCESS EXCLUSIVE on the index until commit, and each statement on the table waits behind that. So each
-- index has a file, and with it a transaction, of its own.
set local lock_timeout = '500ms';
alter index public.merge_bot_stagings_pull_requests set (fastupdate = off);

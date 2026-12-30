-- 20261230170018_comments_search_fastupdate.up.sql
--
-- comments_search files each comment as it is written. With fastupdate on, a GIN index keeps new
-- entries in a pending list, and the write that fills the list files all of it, while it holds its
-- own rows: a batch of the copy of the moved posts (store/moved_posts_copy.go) then holds back a
-- write of the release before to one of its posts for seconds.
--
-- The switch takes ACCESS EXCLUSIVE on the index, and every statement on comments opens its indexes,
-- so it stands alone in this transaction: gin_clean_pending_list beside it would hold back each read
-- of comments until the list is filed. The entries that are pending stay until a VACUUM files them.
-- No write files them any more, and a search reads them as before. Half a second of lock_timeout
-- gives waiting readers their turn before the runner tries again.
set local lock_timeout = '500ms';

alter index comments_search set (fastupdate = off);

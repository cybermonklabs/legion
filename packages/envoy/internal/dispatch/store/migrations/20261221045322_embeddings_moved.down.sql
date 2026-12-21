-- The rollback an operator runs by hand, after 20261221045324's and 20261221045323's: no window is
-- then marked a window of a moved post.
drop trigger embeddings_moved_mark on embeddings;
drop function embeddings_moved_mark();
alter table embeddings drop column moved;

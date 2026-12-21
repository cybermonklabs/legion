-- The rollback an operator runs by hand: moved_comment_vectors then stops following the windows
-- of the moved posts, and the copies it holds go stale.
drop trigger embeddings_moved_copy_truncate on embeddings;
drop trigger embeddings_moved_copy_delete on embeddings;
drop trigger embeddings_moved_copy_update on embeddings;
drop trigger embeddings_moved_copy_insert on embeddings;
drop function embeddings_moved_copy();

-- The rollback an operator runs by hand: the delete of a moved post's comment no longer takes its
-- key, and a hard delete leaves its copies in moved_comment_vectors.
drop trigger comments_moved_delete_key on comments;
drop function comments_moved_delete_key();

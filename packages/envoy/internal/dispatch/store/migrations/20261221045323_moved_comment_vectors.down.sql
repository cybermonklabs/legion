-- The rollback an operator runs by hand, after 20261221045324's: the copies of the moved posts'
-- windows go with the table and each of its partitions.
drop table moved_comment_vectors;
drop function moved_comment_vectors_partition_name(text);

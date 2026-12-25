-- 20261224170110_moved_posts_copy.down.sql
--
-- Drops the copy's record and order. The rows the copy carried stay: they are moved posts' comment-
-- side rows, which later writes of either build may have changed since.
drop table moved_posts_copy_threads;
drop table moved_posts_copy;

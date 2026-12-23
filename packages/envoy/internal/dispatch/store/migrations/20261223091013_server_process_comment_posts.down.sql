-- The rollback an operator runs by hand: with the table gone, no read can tell a process of a
-- build that writes posts as comments from one of an earlier build.
drop table server_process_comment_posts;

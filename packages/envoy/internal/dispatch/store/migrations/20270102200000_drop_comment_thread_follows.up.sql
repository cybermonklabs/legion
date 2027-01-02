-- 20270102200000_drop_comment_thread_follows.up.sql: who follows a thread is a link of the graph, and the table that held it goes.
--
-- The table points to comments, so its drop takes ACCESS EXCLUSIVE on comments too, for a catalog-only change. At each
-- try the migration first waits half a second at most for comments alone, and then does not wait for the table that goes. So a
-- read or write of a comment queues behind it for half a second at most, and the runner tries again where another transaction
-- holds either.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
lock table public.comments in access exclusive mode;
lock table public.comment_thread_follows in access exclusive mode nowait;
drop function public.comment_thread_follow_linked(public.comment_thread_follows);
-- RELEASE_WITHOUT_THE_TABLE stopped using comment_thread_follows.
-- squawk-ignore ban-drop-table
drop table public.comment_thread_follows;
drop function public.comment_thread_follows_link();
drop function public.link_comment_thread_follow(uuid, text);
drop function public.comment_thread_follows_row_security_stamp();

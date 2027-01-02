-- 20270102035500_drop_comment_thread_follows.up.sql: who follows a thread is a link of the graph, and the table that held it goes.
--
-- The table points to comments, so its drop takes ACCESS EXCLUSIVE on comments too, for a catalog-only change. At each
-- try the migration first waits half a second at most for comments alone, and then does not wait for the table that goes. So a
-- read or write of a comment queues behind it for half a second at most, and the runner tries again where another transaction
-- holds either.
--
-- The key fill left the table in an earlier release, and no release after this one knows its row in key_fills: a restore
-- that opens every step again would find nothing that ends it.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
lock table public.comments in access exclusive mode;
lock table public.comment_thread_follows in access exclusive mode nowait;
-- squawk-ignore ban-drop-function
drop function public.comment_thread_follow_linked(public.comment_thread_follows);
-- RELEASE_WITHOUT_THE_TABLE stopped using comment_thread_follows.
-- squawk-ignore ban-drop-table
drop table public.comment_thread_follows;
-- squawk-ignore ban-drop-function
drop function public.comment_thread_follows_link();
-- squawk-ignore ban-drop-function
drop function public.link_comment_thread_follow(uuid, text);
-- squawk-ignore ban-drop-function
drop function public.comment_thread_follows_row_security_stamp();
delete from public.key_fills where table_name = 'comment_thread_follows';

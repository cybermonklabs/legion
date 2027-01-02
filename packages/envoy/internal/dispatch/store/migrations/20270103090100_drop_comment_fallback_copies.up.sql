-- The second copies of a comment to a session or a role. Nothing points to the table, and it points to nothing.
--
-- Each release before v@RELEASE@ reads the table when a role's notice ends undelivered, and without the table it never ends
-- that notice. So this file runs only once the rollback floor is v@RELEASE@ or above: from there on no release writes or reads
-- it, because the outbox delivers each comment.
--
-- No .down.sql: a release at or above the rollback floor runs without the table.
set local lock_timeout = '500ms';
lock table public.comment_fallback_copies in access exclusive mode nowait;
-- legion-envoy-v@RELEASE@ stopped using comment_fallback_copies.
-- squawk-ignore ban-drop-table
drop table public.comment_fallback_copies;
drop function public.comment_fallback_copies_row_security_stamp();
-- No release knows the table's row in key_fills from here on, so none would end it once a restore had opened it.
delete from public.key_fills where table_name = 'comment_fallback_copies';

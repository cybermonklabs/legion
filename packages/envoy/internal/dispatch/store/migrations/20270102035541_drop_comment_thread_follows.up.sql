-- 20270102035541_drop_comment_thread_follows.up.sql: who follows a thread is a link of the graph, and the table that held it goes.
--
-- The table points to comments, so its drop takes ACCESS EXCLUSIVE on comments too, for a catalog-only change. At each
-- try the migration first waits half a second at most for comments alone, and then does not wait for the table that goes. So a
-- read or write of a comment queues behind it for half a second at most, and the runner tries again where another transaction
-- holds either.
--
-- PostgreSQL lets a table go that the body of a function names, and the function then fails at its next call. So the last step
-- stops the migration where such a function is left.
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
do $$
declare
  named text;
begin
  select string_agg(p.oid::regprocedure::text, ', ' order by p.proname) into named
    from pg_catalog.pg_proc p
   where p.pronamespace = 'public'::regnamespace and position('comment_thread_follow' in p.prosrc) <> 0;
  if named is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('functions that name the table comment_thread_follows: %s. Nothing was dropped, and the release before goes on', named);
  end if;
end
$$;

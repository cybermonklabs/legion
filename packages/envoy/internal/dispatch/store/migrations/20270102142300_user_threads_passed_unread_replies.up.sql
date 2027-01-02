-- 20270102142300_user_threads_passed_unread_replies.up.sql: a reply can be unread although the person read its conversation until
-- a later time.
--
-- passed_unread_replies holds the ids of such replies of a conversation with an agent, and null where there is none. uncovered
-- cannot say it: it names the replies that a dismissal leaves out, also those that the person has read since.
--
-- This build reads the list and takes replies off it. The release before it does not know the list, and counts each reply up
-- to read_through as read. So nothing may put a reply on the list while that release can serve.
--
-- Locks: ACCESS EXCLUSIVE on user_threads for a change of the catalog alone. 20270102142301 validates the check. lock_timeout
-- bounds the wait for the lock, and the runner tries the file again.
set local lock_timeout = '500ms';

alter table public.user_threads
  add column passed_unread_replies uuid[],
  add constraint user_threads_passed_unread_replies_of_an_agent check (passed_unread_replies is null or agent_session_id is not null) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (passed_unread_replies) on public.user_threads to dispatch_reader;
  end if;
end
$$;

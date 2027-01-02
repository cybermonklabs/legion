-- 20270102112002_conversations_stand_in_user_threads.up.sql: user_threads can hold a person's conversation with an agent.
--
-- agent_session_id names the agent of such a row, and project_key is empty there. A row names exactly one of the two: the
-- project of a thread, or the agent of a conversation. Every row that stands now names a project. The release before this
-- one writes no other row, and takes a row without a project for no thread.
--
-- uncovered is that of user_agent_comment_thread_dismissed: null where the dismissal covers every reply, else the ids of the
-- replies that it leaves out.
--
-- Locks: ACCESS EXCLUSIVE on user_threads while the constraint reads the table once. lock_timeout bounds the wait for the
-- lock, and the runner tries the file again.
set local lock_timeout = '500ms';

alter table public.user_threads
  add column agent_session_id text,
  add column uncovered uuid[],
  -- squawk-ignore ban-drop-not-null
  alter column project_key drop not null,
  -- squawk-ignore constraint-missing-not-valid
  add constraint user_threads_project_or_agent check (num_nonnulls(project_key, agent_session_id) = 1);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (agent_session_id, uncovered) on public.user_threads to dispatch_reader;
  end if;
end
$$;

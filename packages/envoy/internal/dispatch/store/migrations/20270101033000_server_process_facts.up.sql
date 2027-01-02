-- The database itself keeps the six tables below for the builds that still name them.
--
-- A build before this one registers what it can do in a table of its own for each fact, and asks
-- those tables whether a build without the fact still runs. Each fact of the first five tables is
-- older than v65.6.0 (14607803), and the rollback floor is later, so no build that can run lacks it,
-- and this release neither writes those tables nor asks. No release from v92.0.0 on writes
-- the sixth.
--   - server_process_rank_lock_order, server_process_keyword_spec_vectors,
--     server_process_version_forms, server_process_fence_protocols and
--     server_process_excerpts_owed_by_document: server_process_facts_kept writes the row of each
--     process that registers, with the value that every build from the floor on registers, and
--     deletes it with the process. Without the row, an older build that serves beside this one
--     would stop its version pass and its narrowing of keyword versions, would answer
--     409 RANK_CONTENDED and 503 FENCE_NOT_CHECKED, and would owe excerpts twice.
--   - server_process_mergeable_barriers: a release from v92.0.0 on writes no row here, but deletes its
--     own process's, so the table stays while one of them can run. server_process_facts_kept deletes
--     a row that is left with its process, whichever build deletes that.
--
-- legion_fence_activation refused the registration of a process with no fence row while a fence
-- stands. A process of this build has none until the trigger above has run, and every build that
-- can run checks the fence, so the function now lets each registration pass. Its trigger stays.
--
-- Once the rollback floor is a build that carries this migration, one migration drops
-- server_process_facts_kept with its trigger, server_processes_legion_fence_activation with its
-- function, the six tables, and server_processes.keyword_spec_vectors and
-- .excerpts_owed_by_document, which a few databases hold from an earlier text of two migrations and
-- nothing reads.
--
-- create trigger takes SHARE ROW EXCLUSIVE on server_processes until the commit. The heartbeat of
-- each process waits behind it, and it waits for the lock for at most the lock_timeout below; the
-- runner tries the migration again after a refusal.
set local lock_timeout = '500ms';

create function public.server_process_facts_kept() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    delete from public.server_process_rank_lock_order where instance = old.instance;
    delete from public.server_process_keyword_spec_vectors where instance = old.instance;
    delete from public.server_process_version_forms where instance = old.instance;
    delete from public.server_process_fence_protocols where instance = old.instance;
    delete from public.server_process_excerpts_owed_by_document where instance = old.instance;
    delete from public.server_process_mergeable_barriers where instance = old.instance;
    return null;
  end if;
  insert into public.server_process_rank_lock_order (instance, rank_lock_order)
    values (new.instance, 1) on conflict (instance) do nothing;
  insert into public.server_process_keyword_spec_vectors (instance, keyword_spec_vectors)
    values (new.instance, 1) on conflict (instance) do nothing;
  insert into public.server_process_version_forms (instance, version_forms)
    values (new.instance, 2) on conflict (instance) do nothing;
  insert into public.server_process_fence_protocols (instance, fence_protocol)
    values (new.instance, 1) on conflict (instance) do nothing;
  insert into public.server_process_excerpts_owed_by_document (instance)
    values (new.instance) on conflict (instance) do nothing;
  return null;
end $$;
revoke execute on function public.server_process_facts_kept() from public;

create or replace function public.legion_fence_activation() returns trigger
language plpgsql as $$
begin
  return new;
end $$;

create trigger server_process_facts_kept after insert or delete
  on public.server_processes for each row execute function public.server_process_facts_kept();

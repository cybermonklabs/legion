-- server_processes holds mergeable_read_since, the cutoff of a process with an enabled merge bot, and
-- the database itself keeps the six tables below for the builds that still read them.
--
-- A build before this one registers what it can do in a table of its own for each fact, and asks
-- those tables whether a build without the fact still runs. Each fact of the first five tables is
-- older than the rollback floor (v65.6.0, 14607803), so no build that can run lacks it, and this
-- release neither writes those tables nor asks. The sixth holds the cutoff, which the new column
-- replaces.
--   - server_process_rank_lock_order, server_process_keyword_spec_vectors,
--     server_process_version_forms, server_process_fence_protocols and
--     server_process_excerpts_owed_by_document: server_process_facts_kept writes the row of each
--     process that registers, with the value that every build from the floor on registers, and
--     deletes it with the process. Without the row, an older build that serves beside this one
--     would stop its version pass and its narrowing of keyword versions, would answer
--     409 RANK_CONTENDED and 503 FENCE_NOT_CHECKED, and would owe excerpts twice.
--   - server_process_mergeable_barriers: server_process_facts_kept copies the column of a process of
--     this build there, and server_process_barrier_copied copies the row of an older build's
--     process into its column. Each writes only a value that differs, so neither starts the other
--     again.
--
-- legion_fence_activation refused the registration of a process with no fence row while a fence
-- stands. A process of this build has none until the trigger above has run, and every build that
-- can run checks the fence, so the function now lets each registration pass. Its trigger stays.
--
-- Once the rollback floor is a build that carries this migration, one migration drops the two
-- functions with their triggers, server_processes_legion_fence_activation with its function, the six
-- tables, and server_processes.keyword_spec_vectors and .excerpts_owed_by_document, which a few
-- databases hold from an earlier text of two migrations and nothing reads.
--
-- alter table takes ACCESS EXCLUSIVE on server_processes for a nullable column with no default, which
-- rewrites no row. The heartbeat of each process waits behind it for at most the lock_timeout below,
-- and the runner tries the migration again after a refusal. The registry holds one row for each
-- process, so the copy of the cutoffs is a few rows.
set local lock_timeout = '500ms';

alter table public.server_processes add column mergeable_read_since timestamptz;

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
  if tg_op = 'INSERT' then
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
  end if;
  if new.mergeable_read_since is not null then
    insert into public.server_process_mergeable_barriers as b (instance, read_since)
      values (new.instance, new.mergeable_read_since)
      on conflict (instance) do update set read_since = excluded.read_since
        where b.read_since <> excluded.read_since;
  end if;
  return null;
end $$;
revoke execute on function public.server_process_facts_kept() from public;

create function public.server_process_barrier_copied() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  update public.server_processes set mergeable_read_since = new.read_since
    where instance = new.instance and mergeable_read_since is distinct from new.read_since;
  return null;
end $$;
revoke execute on function public.server_process_barrier_copied() from public;

create or replace function public.legion_fence_activation() returns trigger
language plpgsql as $$
begin
  return new;
end $$;

create trigger server_process_facts_kept after insert or update of mergeable_read_since or delete
  on public.server_processes for each row execute function public.server_process_facts_kept();
create trigger server_process_barrier_copied after insert or update of read_since
  on public.server_process_mergeable_barriers for each row execute function public.server_process_barrier_copied();

update public.server_processes p set mergeable_read_since = b.read_since
  from public.server_process_mergeable_barriers b where b.instance = p.instance;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (mergeable_read_since) on public.server_processes to dispatch_reader;
  end if;
end $$;

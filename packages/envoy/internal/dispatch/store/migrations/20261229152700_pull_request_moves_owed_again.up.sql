-- Owe again, once, the moves the build before settled (INFRA-3663, INFRA-10496).
-- The build before deletes from pull_request_moves_owed a move that this build still makes: a row
-- keyed under a fork whose url names the fork's parent. The moves pass waits until every live
-- process serves this build (processes.EveryLiveServes). It then puts each row that
-- pull_request_heads_moves_to names back into pull_request_moves_owed with owed_again set, once,
-- and records that under the pass parent-pull-request-moves-owed-again of release_pass_receipts.
-- A move owed again is checked from stored evidence alone, with no GitHub request, so the pass
-- spends no call on it (the call budget). A boolean with a constant default changes only the
-- catalog, and older writers name their columns and leave it false. Rollback needs only the
-- older image.
alter table pull_request_moves_owed add column owed_again boolean not null default false;

-- A write that owes a move makes it live again, as a new debt is: its check may ask GitHub.
create or replace function pull_request_moves_owe() returns trigger language plpgsql as $$
begin
  insert into pull_request_moves_owed (repo, number) values (new.repo, new.number)
  on conflict (repo, number) do update set revision = default, owed_again = false;
  return null;
end $$;

-- A delete of an owed move that this build's settle did not make takes the pass's receipt away,
-- so the pass runs again once every live process serves this build: after a rollback, the build
-- before deletes the moves that this build put back, and the moves owed since the pass.
create function pull_request_moves_owed_gone() returns trigger language plpgsql as $$
begin
  if coalesce(current_setting('dispatch.move_settle', true), '') <> 'on' then
    delete from release_pass_receipts where pass = 'parent-pull-request-moves-owed-again';
  end if;
  return null;
end $$;

create trigger pull_request_moves_owed_gone_delete
  after delete on pull_request_moves_owed
  for each row execute function pull_request_moves_owed_gone();

-- Keep the trigger function callable through its table and remove the default PUBLIC grant.
revoke execute on function public.pull_request_moves_owed_gone() from public;

-- This build settles a move through this function, which marks its own delete for the trigger.
-- A newer revision survives the delete.
create function pull_request_move_settle(move_repo text, move_number integer, seen_revision bigint)
returns void language plpgsql as $$
begin
  perform set_config('dispatch.move_settle', 'on', true);
  delete from pull_request_moves_owed
  where repo = move_repo and number = move_number and revision <= seen_revision;
  perform set_config('dispatch.move_settle', '', true);
end $$;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (owed_again) on public.pull_request_moves_owed to dispatch_reader;
  end if;
end $$;

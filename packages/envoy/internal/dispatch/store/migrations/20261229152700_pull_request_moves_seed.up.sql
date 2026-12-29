-- The first uniform-fleet pass claims this row and owes the unchecked historical moves in one
-- statement. It counts their installation and guard requests against the shared pass budget.
-- Existing debts keep their revisions. The previous release can still write its named columns.
alter table pull_request_moves_owed add column historical boolean not null default false;

create table pull_request_moves_seed (
    singleton boolean primary key default true check (singleton)
);

-- Keep the checked revision when the previous build deletes an eligible move
-- from its queue. The previous build continues to write and settle that queue.
create table pull_request_moves_retained (
    repo text not null,
    -- Pull-request numbers use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    revision bigint not null,
    primary key (repo, number)
);

create function pull_request_moves_retain() returns trigger language plpgsql as $$
begin
  insert into pull_request_moves_retained (repo, number, revision)
  select old.repo, old.number, old.revision
  from pull_request_heads h
  where h.repo = old.repo and h.number = old.number
    and pull_request_heads_moves_to(h.repo, h.number, h.url, h.read_via) is not null
  on conflict (repo, number) do update
    set revision = greatest(pull_request_moves_retained.revision, excluded.revision);
  return null;
end $$;

create trigger pull_request_moves_retain_delete
  after delete on pull_request_moves_owed
  for each row execute function pull_request_moves_retain();

-- The second delete sees any row the first delete's trigger just retained.
-- A newer revision survives both deletes.
create function pull_request_move_settle(move_repo text, move_number integer, seen_revision bigint)
returns void language plpgsql as $$
begin
  delete from pull_request_moves_owed
  where repo = move_repo and number = move_number and revision <= seen_revision;
  delete from pull_request_moves_retained
  where repo = move_repo and number = move_number and revision <= seen_revision;
end $$;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (historical) on public.pull_request_moves_owed to dispatch_reader;
    grant select (singleton) on public.pull_request_moves_seed to dispatch_reader;
    grant select (repo, number, revision) on public.pull_request_moves_retained to dispatch_reader;
  end if;
end $$;

-- Recover eligible moves the previous build settled before this migration, and retain the
-- checked revision when it deletes an eligible move afterward. The original queue stays
-- writable by the previous build.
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

-- Keep the retained-move trigger callable through its table and remove the default PUBLIC grant.
revoke execute on function public.pull_request_moves_retain() from public;

-- CREATE TRIGGER holds off deletes on the original queue until commit. The backfill sees
-- deletes that committed before that lock, and later deletes run the trigger.
insert into pull_request_moves_retained (repo, number, revision)
select h.repo, h.number, 0
from pull_request_heads h
where pull_request_heads_moves_to(h.repo, h.number, h.url, h.read_via) is not null
  and not exists (
    select 1 from pull_request_moves_owed o where o.repo = h.repo and o.number = h.number
  );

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
    grant select (repo, number, revision) on public.pull_request_moves_retained to dispatch_reader;
  end if;
end $$;

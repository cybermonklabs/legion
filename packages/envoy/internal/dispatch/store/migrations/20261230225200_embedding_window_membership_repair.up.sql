-- Creates the progress and the list of owners of one repair, which gives the windows that an
-- earlier writer left stale their current block IDs. The block-index worker fills the list once the
-- transactions that were open before the migration have ended, and works it off.
-- embedding_window_membership_owed.reason says why an owner keeps the block IDs that it has. The
-- triggers refuse a completion while an owner without a reason is listed, and a new owner after it.
create table embedding_window_membership_repair (
  id boolean primary key default true check (id),
  writers_drained_at timestamptz,
  seed_kind bigint not null default 0 check (seed_kind between 0 and 4),
  after_id uuid,
  completed_at timestamptz,
  constraint embedding_window_membership_repair_seed check (seed_kind < 4 or after_id is null),
  constraint embedding_window_membership_repair_completion check (
    completed_at is null or (writers_drained_at is not null and seed_kind = 4)),
  constraint embedding_window_membership_repair_drain check (
    writers_drained_at is not null or (seed_kind = 0 and after_id is null))
);
insert into embedding_window_membership_repair (id) values (true);

create table embedding_window_membership_owed (
  kind text not null check (kind in ('document', 'comment', 'message', 'ask')),
  id uuid not null,
  reason text check (reason <> ''),
  primary key (kind, id)
);

create function embedding_window_membership_guard() returns trigger language plpgsql as $$
begin
  if tg_table_name = 'embedding_window_membership_owed' then
    perform from public.embedding_window_membership_repair where id and completed_at is null for update;
    if not found then
      raise exception 'window membership repair is complete or its progress is missing' using errcode = '23514';
    end if;
  elsif new.completed_at is not null and exists (select from public.embedding_window_membership_owed where reason is null) then
    raise exception 'window membership repair still has an owner without a stored refusal' using errcode = '23514';
  end if;
  return new;
end $$;
revoke execute on function embedding_window_membership_guard() from public;
create trigger embedding_window_membership_owed_guard before insert or update on embedding_window_membership_owed
for each statement execute function embedding_window_membership_guard();
create trigger embedding_window_membership_completion_guard before update on embedding_window_membership_repair
for each row execute function embedding_window_membership_guard();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, writers_drained_at, seed_kind, after_id, completed_at)
      on public.embedding_window_membership_repair to dispatch_reader;
    grant select (kind, id, reason) on public.embedding_window_membership_owed to dispatch_reader;
  end if;
end
$$;

lock table public.comments in access exclusive mode;

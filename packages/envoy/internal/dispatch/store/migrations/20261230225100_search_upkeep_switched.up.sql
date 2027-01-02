-- search_upkeep_switched holds a row once search upkeep has been activated on this database. The
-- trigger on search_upkeep_state writes it in the activation's own transaction, and a reset of
-- search_upkeep_state leaves it.
--
-- Nothing reads the row here, and every function of the older upkeep keeps its body.
--
-- The one existing table this locks is search_upkeep_state. create trigger takes SHARE ROW
-- EXCLUSIVE, so an activation commits before the backfill below reads the row, or waits and meets
-- the trigger.
create table public.search_upkeep_switched (
  id boolean primary key default true check (id)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id) on public.search_upkeep_switched to dispatch_reader;
  end if;
end
$$;

create function public.search_upkeep_has_switched() returns boolean
language plpgsql stable as $$
begin
  return exists (select from public.search_upkeep_switched);
end $$;
revoke execute on function public.search_upkeep_has_switched() from public;
grant execute on function public.search_upkeep_has_switched() to dispatch_app;

create function public.search_upkeep_record_switch() returns trigger
language plpgsql as $$
begin
  insert into public.search_upkeep_switched (id) values (true) on conflict (id) do nothing;
  return null;
end $$;
revoke execute on function public.search_upkeep_record_switch() from public;

create trigger search_upkeep_state_switched
  after insert or update of activated_at on public.search_upkeep_state
  for each row when (new.activated_at is not null)
  execute function public.search_upkeep_record_switch();

insert into public.search_upkeep_switched (id)
select true from public.search_upkeep_state where activated_at is not null;

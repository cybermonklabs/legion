-- Holds join the existing access-loss outbox. Earlier notes read as ordinary losses.
alter table public.access_losses
  add column held boolean not null default false,
  add constraint access_losses_held_person check (not held or (person <> '' and project = '' and not limited));

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (held) on public.access_losses to dispatch_reader;
  end if;
end
$$;

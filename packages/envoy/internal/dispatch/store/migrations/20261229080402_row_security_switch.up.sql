-- 20261229080402_row_security_switch.up.sql - whether an operator has turned the row policies on for requests.
--
-- row_security_switch holds one row. turned_on_at is null while the switch is off. seen_at is written by a second
-- transaction, after the one that wrote turned_on_at has committed, so each transaction that began after seen_at sees
-- the switch on, and one that began before it may not. `envoy-dispatch row-security` writes the row, and no server and
-- no request does.
--
-- dispatch_role_for_build takes a missing row for a fault and lets the policies judge. So the row is made here, and a
-- trigger refuses to take it away: turning the switch off empties both times.
--
-- This makes a new table and changes no other, and no earlier build names it, so a rollback is an image rollback. It
-- comes before the function that reads it, which a server of an earlier build may ask from then on.
create table public.row_security_switch (
  singleton boolean primary key default true check (singleton),
  turned_on_at timestamptz,
  seen_at timestamptz,
  check (seen_at is null or turned_on_at is not null)
);

insert into public.row_security_switch default values;

create function public.row_security_switch_keep_row() returns trigger language plpgsql
set search_path = pg_catalog, public, pg_temp
as $$
begin
  raise exception 'row_security_switch keeps its row: to turn the switch off, empty turned_on_at and seen_at';
end
$$;

revoke all on function public.row_security_switch_keep_row() from public;

create trigger row_security_switch_keep_row before delete or truncate on public.row_security_switch
  for each statement execute function public.row_security_switch_keep_row();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (singleton, turned_on_at, seen_at) on public.row_security_switch to dispatch_reader;
  end if;
end
$$;

revoke all on public.row_security_switch from public, dispatch_app;
alter table public.row_security_switch enable row level security;
create policy dispatch_row_security on public.row_security_switch to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.row_security_switch
  using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));

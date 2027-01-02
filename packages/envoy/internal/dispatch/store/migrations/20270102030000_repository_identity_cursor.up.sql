-- The repository whose GitHub identity the background step asked for last, so that the next pass goes on behind it.
create table public.repository_identity_cursor (
  singleton boolean primary key default true check (singleton),
  repository text not null
);
alter table public.repository_identity_cursor enable row level security;
create policy dispatch_row_security on public.repository_identity_cursor to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.repository_identity_cursor using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.repository_identity_cursor from public, dispatch_app, dispatch_row_limited;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (singleton, repository) on public.repository_identity_cursor to dispatch_reader;
  end if;
end
$$;

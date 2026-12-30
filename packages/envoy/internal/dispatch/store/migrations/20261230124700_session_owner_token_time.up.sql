set local lock_timeout = '500ms';
alter table public.session_owners add column token_issued_at timestamptz;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (token_issued_at) on public.session_owners to dispatch_reader;
  end if;
end
$$;

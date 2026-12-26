-- A first tie must dirty the session before any published person edge exists.
set local lock_timeout = '500ms';

create trigger scope_cache_session_owners after insert or update or delete on public.session_owners
  for each row execute function public.scope_cache_access_written();
create trigger scope_cache_session_owners_truncate after truncate on public.session_owners
  for each statement execute function public.scope_cache_truncated();
alter table public.session_owners enable always trigger scope_cache_session_owners;
alter table public.session_owners enable always trigger scope_cache_session_owners_truncate;

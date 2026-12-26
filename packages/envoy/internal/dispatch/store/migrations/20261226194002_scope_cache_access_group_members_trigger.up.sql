-- Each existing relation gets a separate migration so rolling writers never wait behind
-- two held trigger-installation locks. ALWAYS ROW triggers cover logical apply and replica.
set local lock_timeout = '500ms';

create trigger scope_cache_access_group_members after insert or update or delete on public.access_group_members
  for each row execute function public.scope_cache_access_written();
create trigger scope_cache_access_group_members_truncate after truncate on public.access_group_members
  for each statement execute function public.scope_cache_truncated();
alter table public.access_group_members enable always trigger scope_cache_access_group_members;
alter table public.access_group_members enable always trigger scope_cache_access_group_members_truncate;

-- A tied person's membership kind can change another session's content access.
-- This transaction locks people alone under the rolling-writer wait bound.
set local lock_timeout = '500ms';

create trigger scope_cache_people after insert or delete on public.people
  for each row execute function public.scope_cache_access_written();
create trigger scope_cache_people_update after update on public.people
  for each row when ((old.email,old.member_kind) is distinct from (new.email,new.member_kind))
  execute function public.scope_cache_access_written();
create trigger scope_cache_people_truncate after truncate on public.people
  for each statement execute function public.scope_cache_truncated();
alter table public.people enable always trigger scope_cache_people;
alter table public.people enable always trigger scope_cache_people_update;
alter table public.people enable always trigger scope_cache_people_truncate;

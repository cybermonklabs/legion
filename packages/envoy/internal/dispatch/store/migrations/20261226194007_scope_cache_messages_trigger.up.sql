-- A message's issue owns both its scope selection and project admission.
-- This transaction locks messages alone under the rolling-writer wait bound.
set local lock_timeout = '500ms';

create trigger scope_cache_messages after insert or delete on public.messages
  for each row execute function public.scope_cache_source_written('message');
create trigger scope_cache_messages_update after update on public.messages
  for each row when ((old.id,old.issue_key) is distinct from (new.id,new.issue_key))
  execute function public.scope_cache_source_written('message');
create trigger scope_cache_messages_truncate after truncate on public.messages
  for each statement execute function public.scope_cache_truncated();
alter table public.messages enable always trigger scope_cache_messages;
alter table public.messages enable always trigger scope_cache_messages_update;
alter table public.messages enable always trigger scope_cache_messages_truncate;

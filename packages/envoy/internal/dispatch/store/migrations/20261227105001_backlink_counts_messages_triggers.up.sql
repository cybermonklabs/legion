-- pgmigrate:statement-timeout 1s
set local lock_timeout = '500ms';

create function public.backlink_mark_messages() returns trigger language plpgsql as $$
declare
  keys text[] := array[]::text[];
begin
  if tg_op <> 'INSERT' then
    keys := keys || old.id::text;
  end if;
  if tg_op <> 'DELETE' then
    keys := keys || new.id::text;
  end if;
  perform public.backlink_mark_pending('message', keys);
  return null;
end $$;

create trigger backlink_mark_messages_update after update on public.messages
  for each row when ((old.issue_key is null) is distinct from (new.issue_key is null)
    or (old.id is distinct from new.id and (old.issue_key is null or new.issue_key is null)))
  execute function public.backlink_mark_messages();
create trigger backlink_mark_messages_delete after delete on public.messages
  for each row when (old.issue_key is null)
  execute function public.backlink_mark_messages();
create trigger backlink_mark_messages_truncate before truncate on public.messages
  for each statement execute function public.backlink_mark_truncate();
alter table public.messages enable always trigger backlink_mark_messages_update;
alter table public.messages enable always trigger backlink_mark_messages_delete;
alter table public.messages enable always trigger backlink_mark_messages_truncate;

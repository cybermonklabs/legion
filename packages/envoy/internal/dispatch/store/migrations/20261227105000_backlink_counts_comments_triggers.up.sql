-- pgmigrate:statement-timeout 1s
set local lock_timeout = '500ms';

create function public.backlink_mark_comments() returns trigger language plpgsql as $$
declare
  keys text[] := array[]::text[];
begin
  if tg_op <> 'INSERT' then
    keys := keys || old.id::text;
  end if;
  if tg_op <> 'DELETE' then
    keys := keys || new.id::text;
  end if;
  perform public.backlink_mark_pending('comment', keys);
  return null;
end $$;

create trigger backlink_mark_comments_update after update on public.comments
  for each row when ((old.issue_key is null and old.artifact_id is null) is distinct from (new.issue_key is null and new.artifact_id is null)
    or (old.id is distinct from new.id and ((old.issue_key is null and old.artifact_id is null) or (new.issue_key is null and new.artifact_id is null))))
  execute function public.backlink_mark_comments();
create trigger backlink_mark_comments_delete after delete on public.comments
  for each row when (old.issue_key is null and old.artifact_id is null)
  execute function public.backlink_mark_comments();
create trigger backlink_mark_comments_truncate before truncate on public.comments
  for each statement execute function public.backlink_mark_truncate();
alter table public.comments enable always trigger backlink_mark_comments_update;
alter table public.comments enable always trigger backlink_mark_comments_delete;
alter table public.comments enable always trigger backlink_mark_comments_truncate;

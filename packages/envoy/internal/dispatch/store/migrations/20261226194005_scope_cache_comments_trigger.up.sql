-- Reply, anchor and quoted-holder changes can alter a source's dependency topology.
-- Ordinary text writes already have list marks and need no new projection fact.
set local lock_timeout = '500ms';

create trigger scope_cache_comments after insert or delete on public.comments
  for each row execute function public.scope_cache_source_written('comment');
create trigger scope_cache_comments_update after update on public.comments
  for each row when ((old.id,old.issue_key,old.artifact_id,old.ask_id,old.reply_to,old.replies_to_block,old.anchor)
    is distinct from (new.id,new.issue_key,new.artifact_id,new.ask_id,new.reply_to,new.replies_to_block,new.anchor))
  execute function public.scope_cache_source_written('comment');
create trigger scope_cache_comments_truncate after truncate on public.comments
  for each statement execute function public.scope_cache_truncated();
alter table public.comments enable always trigger scope_cache_comments;
alter table public.comments enable always trigger scope_cache_comments_update;
alter table public.comments enable always trigger scope_cache_comments_truncate;

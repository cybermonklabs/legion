-- 20270103010008_reference_excerpt_backoff_closed.up.sql: reference_excerpt_backoff takes no new value.
--
-- The passage of a link comes from the first block that has it, so no excerpt is owed here any more.
set local lock_timeout = '500ms';

create trigger old_links_closed before insert or update of
    artifact_id, version, attempts, next_attempt_at
  on public.reference_excerpt_backoff for each row execute function public.old_links_closed();
alter table public.reference_excerpt_backoff enable always trigger old_links_closed;

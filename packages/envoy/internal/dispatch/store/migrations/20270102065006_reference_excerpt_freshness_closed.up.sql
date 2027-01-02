-- 20270102065006_reference_excerpt_freshness_closed.up.sql: reference_excerpt_freshness takes no new value.
--
-- The passage of a link comes from the first block that has it, so no excerpt is owed here any more.
set local lock_timeout = '500ms';

create trigger old_links_closed before insert or update of
    artifact_id, version
  on public.reference_excerpt_freshness for each row execute function public.old_links_closed();
alter table public.reference_excerpt_freshness enable always trigger old_links_closed;

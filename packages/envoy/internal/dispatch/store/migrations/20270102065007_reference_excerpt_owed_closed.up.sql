-- 20270102065007_reference_excerpt_owed_closed.up.sql: reference_excerpt_owed takes no new value.
--
-- The passage of a link comes from the first block that has it, so no excerpt is owed here any more.
set local lock_timeout = '500ms';

create trigger old_links_closed before insert or update of
    artifact_id, version
  on public.reference_excerpt_owed for each row execute function public.old_links_closed();
alter table public.reference_excerpt_owed enable always trigger old_links_closed;

-- 20270101203004_older_search_upkeep_leaves_embeddings.up.sql: embeddings loses the triggers, the indexes and the columns of
-- the older search upkeep.
--
-- Where search upkeep is active the triggers do nothing, and the failures of an item and the time of its next try stand in
-- embedding_queue. A database whose server removed all of this already gets no lock from this file: it asks the catalog
-- first. Where a part stands, each drop locks embeddings alone, and the wait for that lock ends after a second, so reads
-- and writes of the table never queue behind it for longer. Each index goes before the columns that it reads.
set local lock_timeout = '1s';

do $$
begin
  if exists (select from pg_catalog.pg_trigger where tgrelid = 'public.embeddings'::regclass and not tgisinternal
      and tgname in ('search_coverage_embeddings_insert', 'search_coverage_embeddings_update', 'search_coverage_embeddings_delete', 'search_coverage_embeddings_truncate'))
    or exists (select from pg_catalog.pg_attribute where attrelid = 'public.embeddings'::regclass and not attisdropped
      and attname in ('next_attempt_at', 'attempt_count', 'confirmed_failures', 'dead', 'dead_model')) then
    drop trigger if exists search_coverage_embeddings_insert on public.embeddings;
    drop trigger if exists search_coverage_embeddings_update on public.embeddings;
    drop trigger if exists search_coverage_embeddings_delete on public.embeddings;
    drop trigger if exists search_coverage_embeddings_truncate on public.embeddings;
    drop index if exists public.embeddings_pending;
    drop index if exists public.embeddings_window_unembedded_since;
    drop index if exists public.embeddings_window_embedded_since;
    drop index if exists public.embeddings_dead_model;
    alter table public.embeddings
      drop column if exists next_attempt_at,
      drop column if exists attempt_count,
      drop column if exists confirmed_failures,
      drop column if exists dead,
      drop column if exists dead_model;
  end if;
end
$$;

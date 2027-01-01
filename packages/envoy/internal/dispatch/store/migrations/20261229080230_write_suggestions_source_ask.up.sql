-- pgmigrate:non-transactional
-- A changed ask must find the suggestions made from it without scanning unrelated suggestions.
create index concurrently if not exists write_suggestions_source_ask
    on public.write_suggestions (source_ask_id) where source_ask_id is not null;

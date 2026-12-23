-- pgmigrate:non-transactional
create index concurrently if not exists write_suggestions_source_ask on public.write_suggestions (source_ask_id) where source_ask_id is not null;

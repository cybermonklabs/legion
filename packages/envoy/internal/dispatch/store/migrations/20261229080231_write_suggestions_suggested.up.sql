-- pgmigrate:non-transactional
-- A changed suggested item must find its suggestions without scanning suggestions of other items.
create index concurrently if not exists write_suggestions_suggested
    on public.write_suggestions (suggested_kind, suggested_id);

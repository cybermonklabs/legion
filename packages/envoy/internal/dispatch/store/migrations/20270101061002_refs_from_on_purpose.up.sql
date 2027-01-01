-- pgmigrate:non-transactional
-- Serves refs.deliberateLinksOutQuery, which GET /api/v2/issues/{key}/reference-summary?mentions=false
-- sends: it finds the links set on purpose that an issue's content holds.
-- Without it, that read passes over every mention that the issue's content makes.
create index concurrently if not exists refs_from_on_purpose on refs (from_kind, from_id)
    where kind <> 'mentions';

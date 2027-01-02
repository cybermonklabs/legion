-- pgmigrate:non-transactional
-- Serves dispatch_meaning_owners_queued, which each search at a past time calls for issues, asks and messages: it
-- finds the items of one kind whose copies wait for a repair. Without it, that read passes over the whole queue,
-- which holds every item of a project that has just gone private or public.
create index concurrently if not exists meaning_vectors_owner_repairs_owner_idx
    on public.meaning_vectors_owner_repairs (kind, owner_id);

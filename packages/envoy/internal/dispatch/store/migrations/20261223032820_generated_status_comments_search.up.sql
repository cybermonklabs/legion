-- pgmigrate:non-transactional
-- Matching projected text cannot use an index of the original comment body. Use the
-- generated author to find the comments that need projection without scanning other authors.
create index concurrently if not exists comments_generated_status on public.comments (id)
    where ((author->>'kind' = 'system' and author->>'id' = 'parent-status-rule') is true);

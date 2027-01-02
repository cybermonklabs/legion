-- 20261229080222_removed_documents_read.up.sql - reads the events of removed documents before any table is locked.
--
-- The next file, 20261229080223, reads the same events while it holds artifacts against every save. This file locks no
-- table, so a first read from the disk takes its time here, and the next file finds the pages in memory. It changes nothing.
do $$
begin
  perform removed.id
    from (select (case when (payload -> 'artifact' ->> 'id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (payload -> 'artifact' ->> 'id')::uuid end) as id from public.events where type = 'artifact.removed') removed
   where removed.id is not null;
end
$$;

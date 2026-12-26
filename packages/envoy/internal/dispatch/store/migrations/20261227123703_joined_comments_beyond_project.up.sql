-- pgmigrate:non-transactional
create index concurrently if not exists comments_beyond_project
    on public.comments (project_key) where reader_person is not null or target_owner_required or not (target_project_keys <@ array[project_key]);

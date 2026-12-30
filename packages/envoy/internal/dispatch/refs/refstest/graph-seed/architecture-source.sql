insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
values ('CORE', 'sjawhar/core', 'main', 1, '{"kind":"user","id":"alice"}')
returning id::text

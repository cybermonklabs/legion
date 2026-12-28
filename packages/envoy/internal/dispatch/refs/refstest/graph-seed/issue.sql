insert into issues (key, project_key, number, title, parent_key, created_by, rank)
values ($1, 'CORE', $2, 'Backlink fixture', $3, '{"kind":"user","id":"alice"}', 'U')

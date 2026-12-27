insert into artifacts (project_key, slug, name, kind, created_by)
values ($1, $2, $3, 'doc', '{"kind":"user","id":"alice"}')
returning id::text, ref_key

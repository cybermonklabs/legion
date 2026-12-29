insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
values ($1, $2, $3, $4, 'doc', true, '{"kind":"user","id":"alice"}')
returning id::text, ref_key

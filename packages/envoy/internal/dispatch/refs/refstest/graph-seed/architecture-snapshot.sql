insert into architecture_snapshots (project_key, commit, files) values ('CORE', 'abc123', '{}'::jsonb)
returning id::text

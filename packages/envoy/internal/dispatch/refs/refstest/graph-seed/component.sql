insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
values ('CORE', $1, $1, '', nullif($2, ''), $3::bigint, $4::bigint)

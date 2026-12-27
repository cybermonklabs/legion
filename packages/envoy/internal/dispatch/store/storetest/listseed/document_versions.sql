
	insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
	select id, 1, '# ' || name, '[{"kind":"user","id":"lists-author"}]', $4::timestamptz
	from artifacts where id in ($1::uuid, $2::uuid, $3::uuid)
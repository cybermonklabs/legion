
	insert into user_document_reads (login, artifact_id, version, read_at)
	select $1::text, md5('listseed/mark-document/' || n)::uuid, 1, $3::timestamptz + n * interval '1 minute'
	from generate_series(1, $2::int) n
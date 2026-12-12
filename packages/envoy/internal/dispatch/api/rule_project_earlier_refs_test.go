package api

// These are the ten refs statements at public commit
// 6cf180dcdd9ec2728232c8c3a0c6d0627fd700cf, with Stamp taking its event-id argument.
var ruleProjectEarlierRefsStatements = []struct{ source, sql string }{
	{"docs/block_index.go:1268", `
		update refs set source_seq = $3
		where from_kind = 'artifact' and from_id = $1 and source_seq is null and created_at = $2
	`},
	{"refs/documents.go:41", `delete from refs where from_kind = 'artifact' and from_id = $1`},
	{"refs/excerpts.go:96", `
		with e(kind, id, block_id, text) as (select * from unnest($3::text[], $4::text[], $5::text[], $6::text[])),
		prior as (
			select to_kind, to_id,
			       case when excerpt_version is not null then excerpt_text end as served_text,
			       case when excerpt_version is not null and excerpt_text is not null then coalesce(excerpt_block_id, '') end as served_block
			from refs
			where from_kind = 'artifact' and from_id = $1 and (excerpt_version is null or excerpt_version < $2)
		),
		written as (
			update refs r
			set excerpt_version = $2,
			    (excerpt_block_id, excerpt_text) = (select e.block_id, e.text from e where e.kind = r.to_kind and e.id = r.to_id)
			where r.from_kind = 'artifact' and r.from_id = $1
			  and (r.excerpt_version is null or r.excerpt_version < $2)
			returning r.to_kind, r.to_id, r.excerpt_text as served_text,
			          case when r.excerpt_text is not null then coalesce(r.excerpt_block_id, '') end as served_block
		)
		select w.to_kind, w.to_id from written w join prior p on p.to_kind = w.to_kind and p.to_id = w.to_id
		where (p.served_block, p.served_text) is distinct from (w.served_block, w.served_text)
		order by w.to_kind, w.to_id
	`},
	{"refs/excerpts.go:133", `
			with e(kind, id, block_id, text) as (select * from unnest($3::text[], $4::text[], $5::text[], $6::text[]))
			update refs r
			set excerpt_version = $2,
			    (excerpt_block_id, excerpt_text) = (select e.block_id, e.text from e where e.kind = r.to_kind and e.id = r.to_id)
			where r.from_kind = 'artifact' and r.from_id = $1
			  and (r.excerpt_version is null or r.excerpt_version < $2)
		`},
	{"refs/excerpts.go:454", `
			update refs set excerpt_version = null where from_kind = 'artifact' and from_id = $1
		`},
	{"refs/excerpts.go:466", `
		update refs r set excerpt_version = null
		where r.from_kind = 'artifact' and r.excerpt_version is not null
		  and r.excerpt_version < (
		    select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = r.from_id::uuid
		  )
	`},
	{"refs/rebuild.go:191", `
		delete from refs r
		where not exists (
			select 1 from artifacts a where r.from_kind = 'artifact' and a.id::text = r.from_id
			union all
			select 1 from asks k where r.from_kind = 'ask' and k.id::text = r.from_id
			union all
			select 1 from comments c where r.from_kind = 'comment' and c.id::text = r.from_id
			union all
			select 1 from messages m where r.from_kind = 'message' and m.issue_key is not null and m.id::text = r.from_id
		)
	`},
	{"refs/rebuild.go:722", `delete from refs where from_kind = $1 and from_id = $2`},
	{"refs/refs.go:198", `
			delete from refs
			where from_kind = $1 and from_id = $2 and to_kind = any($5)
			  and not exists (
			    select 1 from unnest($3::text[], $4::text[]) as target(kind, id)
			    where target.kind = refs.to_kind and target.id = refs.to_id
			  )
		`},
	{"refs/refs.go:334", `
			update refs set source_seq = $3
			where from_kind = $1 and from_id = $2 and source_seq is null
		`},
}

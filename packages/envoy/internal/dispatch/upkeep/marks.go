package upkeep

var OwnSources = []string{"issue_text", "issue_item", "count", "window"}

const batchSize = 500

const firstMarks = `select m.id, m.source, m.key
	from unnest($1::text[]) as s(source)
	cross join lateral (
		select id, source, key from search_upkeep_marks
		where source = s.source and source = any($1) and id > $3 and xid < pg_snapshot_xmax(pg_current_snapshot())
		order by id limit $2
	) m
	order by m.id limit $2`

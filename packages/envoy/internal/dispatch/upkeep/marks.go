package upkeep

// OwnSources are the mark sources consumed by search upkeep, not keyword indexing.
var OwnSources = []string{"issue_text", "issue_item", "count", "window"}

const batchSize = 500

// Limit each source first, so the index on (source, id) only reads the beginning of
// each of our sources before the outer query finds the first batch in global id order.
const firstMarks = `select m.id, m.source, m.key
	from unnest($1::text[]) as s(source)
	cross join lateral (
		select id, source, key from search_upkeep_marks
		where source = s.source and source = any($1)
		  and pg_visible_in_snapshot(xid, pg_current_snapshot())
		order by id limit $2
	) m
	order by m.id limit $2`

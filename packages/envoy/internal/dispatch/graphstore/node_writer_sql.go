package graphstore

// SameWriterSQL is the SQL condition that the actor stated, a jsonb value, is the writer of a node
// whose made_by is made: the same author key, kind and id, and the same acting writer, a proven
// session or a personal token. A person at the browser acts through neither, so the condition is
// not true for her: a change that no writer can be proven to have made is another actor's.
func SameWriterSQL(made, stated string) string {
	return `(` + AuthorKeySQL(made) + ` = ` + AuthorKeySQL(stated) +
		` and ` + made + `->>'kind' = ` + stated + `->>'kind' and ` + made + `->>'id' = ` + stated + `->>'id'` +
		` and ` + actingWriterSQL(made) + ` = ` + actingWriterSQL(stated) + `)`
}

func actingWriterSQL(actor string) string {
	return `(case
		when coalesce(` + actor + `->'act'->>'session', '') <> '' and ` + actor + `->'act'->>'session_proven' = 'true'
			then 'session ' || (` + actor + `->'act'->>'session')
		when coalesce(` + actor + `->'act'->>'token_id', '') <> '' then 'token ' || (` + actor + `->'act'->>'token_id')
		when ` + actor + `->>'kind' = 'session' and ` + actor + `->>'proven' = 'true' and coalesce(` + actor + `->>'id', '') <> ''
			then 'session ' || (` + actor + `->>'id')
	end)`
}

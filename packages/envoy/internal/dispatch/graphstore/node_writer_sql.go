package graphstore

// SameWriterSQL is the SQL condition that the actor stated, a jsonb value, is the writer of a node
// whose made_by is made. Either both act through the same proven session or the same personal
// token, with the same author key, kind and id; or both are the same person, of kind user with the
// same non-empty id, and neither stores an act at all. Anything that acts for a person, a session,
// a token or a run of the command bar, is not that person: what it does to her node is another
// actor's, and so is what an act with a field added later does.
func SameWriterSQL(made, stated string) string {
	return `((` + AuthorKeySQL(made) + ` = ` + AuthorKeySQL(stated) +
		` and ` + made + `->>'kind' = ` + stated + `->>'kind' and ` + made + `->>'id' = ` + stated + `->>'id'` +
		` and ` + actingWriterSQL(made) + ` = ` + actingWriterSQL(stated) + `)` +
		` or (` + made + `->>'kind' = 'user' and ` + stated + `->>'kind' = 'user' and coalesce(` + made + `->>'id', '') <> ''` +
		` and ` + made + `->>'id' = ` + stated + `->>'id' and ` + actsAloneSQL(made) + ` and ` + actsAloneSQL(stated) + `))`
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

func actsAloneSQL(actor string) string {
	return `coalesce(nullif(` + actor + `->'act', 'null'::jsonb), '{}'::jsonb) = '{}'::jsonb`
}

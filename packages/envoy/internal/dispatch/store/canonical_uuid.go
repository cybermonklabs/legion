package store

const canonicalUUIDForm = `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`

func CanonicalUUID(text string) string {
	return `(case when ` + text + ` ~ '` + canonicalUUIDForm + `' then (` + text + `)::uuid end)`
}

func CastableUUID(text string) string {
	return `(case when pg_input_is_valid(` + text + `, 'uuid') then (` + text + `)::uuid end)`
}

func LegacyAnchorSpelling(anchor string) string {
	id := anchor + `->>'artifact_id'`
	return `(` + anchor + ` is not null and jsonb_typeof(` + anchor + `->'artifact_id') = 'string'
		  and ` + id + ` !~ '` + canonicalUUIDForm + `' and pg_input_is_valid(` + id + `, 'uuid'))`
}

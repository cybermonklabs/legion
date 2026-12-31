package store

const canonicalUUIDForm = `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`

func CanonicalUUID(text string) string {
	return `(case when ` + text + ` ~ '` + canonicalUUIDForm + `' then (` + text + `)::uuid end)`
}

func CastableUUID(text string) string {
	return `(case when pg_input_is_valid(` + text + `, 'uuid') then (` + text + `)::uuid end)`
}

// BoundUUID is the uuid that a statement's parameter spells, or null where it spells none. The fence keeps the value out of
// the planner's sight: PostgreSQL would cast a value that it knows while it plans, before CastableUUID has checked it.
func BoundUUID(parameter string) string {
	return `(select ` + CastableUUID("bound.id") + ` from (select ` + parameter + `::text as id offset 0) bound)`
}

func LegacyAnchorSpelling(anchor string) string {
	id := anchor + `->>'artifact_id'`
	return `(` + anchor + ` is not null and jsonb_typeof(` + anchor + `->'artifact_id') = 'string'
		  and ` + id + ` !~ '` + canonicalUUIDForm + `' and pg_input_is_valid(` + id + `, 'uuid'))`
}

package store

const canonicalUUIDForm = `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`

func CanonicalUUID(text string) string {
	return `(case when ` + text + ` ~ '` + canonicalUUIDForm + `' then (` + text + `)::uuid end)`
}

func CastableUUID(text string) string {
	return `(case when pg_input_is_valid(` + text + `, 'uuid') then (` + text + `)::uuid end)`
}

// RefreshedAnchor is the SQL of the stored anchor of the row target after a refresh, whose columns are refreshed.quote, orphaned,
// block_id, cleared and torn. An earlier record of a cleared block id stays, and that of torn words does not.
const RefreshedAnchor = `jsonb_set(
	jsonb_set(
		jsonb_set(
			jsonb_set(target.anchor - 'torn_parts', '{quote}', to_jsonb(refreshed.quote)),
			'{orphaned}', to_jsonb(refreshed.orphaned)),
		'{block_id}', coalesce(to_jsonb(refreshed.block_id), 'null'::jsonb)),
	'{cleared_block_id}',
	coalesce(to_jsonb(refreshed.cleared), target.anchor->'cleared_block_id', 'null'::jsonb),
	refreshed.cleared is not null)
	|| case refreshed.torn when '' then '{}'::jsonb else jsonb_build_object('torn_parts', refreshed.torn::jsonb) end`

func LegacyAnchorSpelling(anchor string) string {
	id := anchor + `->>'artifact_id'`
	return `(` + anchor + ` is not null and jsonb_typeof(` + anchor + `->'artifact_id') = 'string'
		  and ` + id + ` !~ '` + canonicalUUIDForm + `' and pg_input_is_valid(` + id + `, 'uuid'))`
}

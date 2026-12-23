package store

const canonicalUUIDForm = `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`

func CanonicalUUID(text string) string {
	return `(case when ` + text + ` ~ '` + canonicalUUIDForm + `' then (` + text + `)::uuid end)`
}

func CastableUUID(text string) string {
	return `(case when pg_input_is_valid(` + text + `, 'uuid') then (` + text + `)::uuid end)`
}

// LegacyAnchorSpelling is the SQL predicate true of an anchor whose artifact_id reads as a uuid
// and is not spelled the canonical way: an upper-case, braced or unhyphenated spelling of a real
// document id, which ::uuid accepts and which no comparison with the canonical text matches.
// Only a release before migration 0148_asks_anchor_artifact_id wrote one, and the one background
// rewrite of those spellings selects its rows by it (docs.Service.FillAnchorArtifactSpellings),
// reads each row again under its owner's lock by it, and guards its update with it.
//
// Inside what CastableUUID admits it is the complement of CanonicalUUID, written from the same
// canonicalUUIDForm so the two can never drift apart, and it is no more indexable than
// CastableUUID is: pg_input_is_valid is stable, not immutable.
//
// jsonb_typeof is there because a JSON number of 32 digits reads through ->> as an unhyphenated
// uuid, while an anchor whose artifact_id is no JSON string names no document at all
// (model.DecodeAnchor). The rewrite changes a spelling and never a JSON type, so such a row is
// no row of it.
func LegacyAnchorSpelling(anchor string) string {
	id := anchor + `->>'artifact_id'`
	return `(` + anchor + ` is not null and jsonb_typeof(` + anchor + `->'artifact_id') = 'string'
		  and ` + id + ` !~ '` + canonicalUUIDForm + `' and pg_input_is_valid(` + id + `, 'uuid'))`
}

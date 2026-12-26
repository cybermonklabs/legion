package store

const (
	CanonicalUUIDPrefix = `(case when `
	CanonicalUUIDMiddle = ` ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (`
	CanonicalUUIDSuffix = `)::uuid end)`
)

func CanonicalUUID(text string) string {
	return CanonicalUUIDPrefix + text + CanonicalUUIDMiddle + text + CanonicalUUIDSuffix
}

func CastableUUID(text string) string {
	return `(case when pg_input_is_valid(` + text + `, 'uuid') then (` + text + `)::uuid end)`
}

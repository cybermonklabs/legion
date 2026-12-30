package store

// FallbackKey keeps a nullable choice of plain key columns searchable through row security;
// PostgreSQL treats COALESCE over a protected row as potentially leaky, unlike CASE.
func FallbackKey(primary, fallback string) string {
	return `(case when ` + primary + ` is not null then ` + primary + ` else ` + fallback + ` end)`
}

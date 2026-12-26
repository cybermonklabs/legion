package store

func FallbackKey(primary, fallback string) string {
	return `(case when ` + primary + ` is not null then ` + primary + ` else ` + fallback + ` end)`
}

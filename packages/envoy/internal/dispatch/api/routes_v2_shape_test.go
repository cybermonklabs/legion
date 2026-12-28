package api

func cmpOr(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

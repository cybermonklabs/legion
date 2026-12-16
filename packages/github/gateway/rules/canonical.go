package rules

import "strings"

// defaultAPIVersion is the X-GitHub-Api-Version GitHub answers a request that names none in.
const defaultAPIVersion = "2022-11-28"

// CanonicalAccept folds the Accept values GitHub answers with its one default JSON representation
// into application/vnd.github+json, and every other value to lowercase with its whitespace
// collapsed, so that two spellings of one representation share a cache key and two
// representations never do.
func CanonicalAccept(accept string) string {
	folded := strings.Join(strings.Fields(strings.ToLower(accept)), " ")
	switch folded {
	case "", "*/*", "application/json", "application/vnd.github+json", "application/vnd.github.v3+json":
		return "application/vnd.github+json"
	}
	return folded
}

// CanonicalAPIVersion is the API version a request is answered in: the one it names, or GitHub's
// default where it names none.
func CanonicalAPIVersion(v string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return defaultAPIVersion
}

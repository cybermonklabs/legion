package api // want `^querykeys: querykeys\.ReadsThroughAHelper pins 2 reads "server\.go: query\[field\]", and the walk finds 1`

import (
	"net/http"
	"net/url"
)

const asOfParameter = "as_of"

func parseQueryInt(query url.Values, field string) {
	_ = query[field] // allowed: one of the two reads the entry pins
}

// parseQueryBool now reads its key as a literal, which the walk resolves.
func parseQueryBool(query url.Values) {
	_ = query["keywords_only"] // want `^querykeys: server\.go reads the query key "keywords_only"`
}

func asOfGate(r *http.Request) {
	query := r.URL.Query()
	_ = query[asOfParameter] // allowed: querykeys.ReadsThroughAHelper pins it
}

package api

import (
	"net/http"
	"net/url"
)

// asOfParameter is the key asOfGate reads.
const asOfParameter = "as_of"

func parseQueryInt(query url.Values, field string) {
	_ = query[field] // allowed: querykeys.ReadsThroughAHelper pins it
}

func parseQueryBool(query url.Values, field string) {
	_ = query[field] // allowed: querykeys.ReadsThroughAHelper pins it
}

func asOfGate(r *http.Request) {
	query := r.URL.Query()
	_ = query[asOfParameter] // allowed: querykeys.ReadsThroughAHelper pins it
}

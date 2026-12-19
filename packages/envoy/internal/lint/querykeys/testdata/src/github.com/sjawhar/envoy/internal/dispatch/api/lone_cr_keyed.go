package api

import "net/url"

func firstValue(query url.Values, key string) string {
	if vals, present := query[key]; present && len(vals) > 0 { // allowed: querykeys.ReadsThroughAHelper pins it
		return vals[0]
	}
	return ""
}

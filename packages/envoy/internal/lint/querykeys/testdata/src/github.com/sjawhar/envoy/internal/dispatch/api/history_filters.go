package api

import "net/url"

// readHistoryBounds reads each bound of a history read through the name its loop holds.
func readHistoryBounds(query url.Values) {
	for _, bound := range []struct{ name string }{{"since"}, {"until"}} {
		name := bound.name
		_ = query[name] // allowed: querykeys.ReadsThroughAHelper pins it
	}
}

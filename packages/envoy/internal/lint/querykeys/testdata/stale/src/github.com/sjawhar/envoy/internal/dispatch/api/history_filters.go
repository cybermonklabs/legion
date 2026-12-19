package api

import "net/url"

func readHistoryBounds(query url.Values) {
	for _, bound := range []struct{ name string }{{"since"}, {"until"}} {
		name := bound.name
		_ = query[name] // allowed: querykeys.ReadsThroughAHelper pins it
	}
}

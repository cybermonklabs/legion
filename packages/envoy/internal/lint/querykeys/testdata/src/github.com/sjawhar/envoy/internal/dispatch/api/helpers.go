package api

import "net/url"

// parsePage is a helper of no route's own file, whose reads any route's struct may name.
func parsePage(query url.Values) {
	_ = query.Get("status")  // allowed: a helper's read, which any route's struct names
	_ = query.Get("nowhere") // want `^querykeys: helpers\.go reads the query key "nowhere"`
}

// readAny reads a key its caller names, which no entry pins.
func readAny(query url.Values, key string) {
	_ = query.Get(key) // want `^querykeys: helpers\.go: Get\(key\) is a read whose key is a parameter of the helper, which the walk cannot follow, and the file holds 1 such reads where querykeys\.ReadsThroughAHelper pins 0: pin the new one there, and check by hand that every key its callers pass is named by a parameters struct$`
}

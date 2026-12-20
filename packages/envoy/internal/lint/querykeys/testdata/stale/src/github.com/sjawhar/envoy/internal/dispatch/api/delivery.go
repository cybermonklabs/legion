package api // want `^querykeys: querykeys\.ReadsThroughAHelper pins 1 reads "delivery\.go: Has\(name\)", and the walk finds 0`

import "net/url"

// readFacet reads its key with Get twice, and no longer with Has.
func readFacet(query url.Values, name string) {
	_ = query.Get(name) // want `^querykeys: delivery\.go: Get\(name\) is a read whose key is a parameter of the helper, which the walk cannot follow, and the file holds 2 such reads where querykeys\.ReadsThroughAHelper pins 1`
	_ = query.Get(name) // want `^querykeys: delivery\.go: Get\(name\) is a read whose key is a parameter of the helper`
}

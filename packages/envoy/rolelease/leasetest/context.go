package leasetest

import "github.com/sjawhar/envoy/rolelease"

// Context is a live-push context of session that sees projects: its id and what a lease records of it. It
// panics on what no lease records, since a fixture alone calls it.
func Context(session string, projects ...string) (string, rolelease.HolderScope) {
	id, scope, err := rolelease.NewHolderScope(session, "named", false, projects)
	if err != nil {
		panic(err)
	}
	return id, scope
}

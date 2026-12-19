package api

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

type server struct{}

// goingRunIsTheCallers no longer asks whether the record names a credential.
func goingRunIsTheCallers(author, caller graphstore.Actor) bool { // want `^goingauthorrule: the going routes call graphstore\.NamesCredential 0 times, want the run's owner test alone \(goingRunIsTheCallers\): a route that does not ask it keeps a rule of its own$`
	return author == caller
}

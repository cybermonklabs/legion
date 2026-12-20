package api

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

type server struct{}

func goingRunIsTheCallers(author, caller graphstore.Actor) bool { // want `^goingauthorrule: the going routes call graphstore\.NamesCredential 0 times, want the run's owner test alone \(goingRunIsTheCallers\): going routes that do not ask it keep a rule of their own$`
	return author == caller
}

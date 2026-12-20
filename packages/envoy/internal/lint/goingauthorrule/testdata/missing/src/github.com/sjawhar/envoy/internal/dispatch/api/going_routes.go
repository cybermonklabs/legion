package api // want `^goingauthorrule: the going routes call graphstore\.NamesCredential 0 times, want the run's owner test alone \(goingRunIsTheCallers\): a route that does not ask it keeps a rule of its own$`

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

type server struct{}

// goingAsker no longer asks the author rule.
func (s *server) goingAsker(actor graphstore.Actor) bool { // want `^goingauthorrule: the going routes call graphstore\.ProvesAuthor 0 times, want the asker's test alone \(goingAsker\)`
	return actor.ID != ""
}

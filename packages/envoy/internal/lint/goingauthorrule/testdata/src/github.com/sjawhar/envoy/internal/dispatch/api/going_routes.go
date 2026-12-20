package api

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

type server struct{}

// goingAsker asks the one author rule for the asker; a comment that names
// graphstore.ProvesAuthor(actor) makes no call.
func (s *server) goingAsker(actor graphstore.Actor) bool {
	return graphstore.ProvesAuthor(actor) // allowed: the asker's test, the one call
}

// goingRunIsTheCallers holds a run's owner to graphstore's test of whether a record names a
// credential.
func goingRunIsTheCallers(author, caller graphstore.Actor) bool {
	return graphstore.NamesCredential(author) && author == caller // allowed: the run's owner test, the one call
}

// goingActorNamesSomebody is the plant: a copy of the author rule.
func goingActorNamesSomebody(a graphstore.Actor) bool { return a.ID != "" } // want `^goingauthorrule: the going routes keep a copy of the author rule \(func goingActorNamesSomebody\): ask graphstore\.ProvesAuthor for the asker and graphstore\.NamesCredential for a run's owner, so no second copy exists to drift from the store's rule$`

// goingActorNamesSomebody of a type is a method, not the function a copy is declared as.
func (s *server) goingActorNamesSomebody() bool { return false } // allowed: a method of the name is no copy of the function

// goingWriter asks the author rule a second time.
func goingWriter(actor graphstore.Actor) bool {
	if graphstore.NamesCredential(actor) { // want `^goingauthorrule: the going routes call graphstore\.NamesCredential 2 times, want the run's owner test alone \(goingRunIsTheCallers\): a second call is a second place the rule is asked, where one decides it$`
		return true
	}
	return graphstore.ProvesAuthor(actor) // want `^goingauthorrule: the going routes call graphstore\.ProvesAuthor 2 times, want the asker's test alone \(goingAsker\)`
}

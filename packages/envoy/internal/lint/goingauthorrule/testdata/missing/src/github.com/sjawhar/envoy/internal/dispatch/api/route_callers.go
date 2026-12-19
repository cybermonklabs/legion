package api // want `^goingauthorrule: the caller rules call graphstore\.ProvesAuthor 0 times, want callerAuthor's test alone \(callerKind\.facts\): a route that does not ask it keeps a rule of its own$`

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// facts of the server is no callerKind.facts, the function that held the call, which is gone.
func (s *server) facts(actor graphstore.Actor) bool { return actor.ID != "" }

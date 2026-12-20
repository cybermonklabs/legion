package api

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

func (s *server) facts(actor graphstore.Actor) bool { return actor.ID != "" } // want `^goingauthorrule: the caller rules call graphstore\.ProvesAuthor 0 times, want callerAuthor's test alone \(callerKind\.facts\): caller rules that do not ask it keep a rule of their own$`

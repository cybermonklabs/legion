package api

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

type callerKind int

const (
	callerSignedIn callerKind = iota
	callerAuthor
)

type callerKindFacts struct {
	refuses func(actor graphstore.Actor) bool
}

// facts is what the file states of each kind of caller rule; callerAuthor's test asks the one
// author rule.
func (kind callerKind) facts() callerKindFacts {
	switch kind {
	case callerAuthor:
		return callerKindFacts{refuses: func(actor graphstore.Actor) bool {
			return !graphstore.ProvesAuthor(actor) // allowed: callerAuthor's test, the one call
		}}
	}
	return callerKindFacts{}
}

// refusesNobody asks the author rule a second time.
func refusesNobody(actor graphstore.Actor) bool {
	return !graphstore.ProvesAuthor(actor) // want `^goingauthorrule: the caller rules call graphstore\.ProvesAuthor 2 times, want callerAuthor's test alone \(callerKind\.facts\): a second call is a second place the rule is asked, where one decides it$`
}

// Package api searches, through one entry point.
package api

import "context"

// server serves the searches.
type server struct{}

// searchParameters is what a search looks for.
type searchParameters struct{}

// runSearch is the search's one entry point; it stores a record of each search it handles.
func (s *server) runSearch(ctx context.Context, origin string, parameters searchParameters) (int, error) {
	return len(origin), ctx.Err()
}

// searchAnswer answers the search routes.
func (s *server) searchAnswer(ctx context.Context) (int, error) {
	return s.runSearch(ctx, "v1_search", searchParameters{}) // allowed: a call in an entry point the census names
}

// goingSearch is the answerer's search, a call in a function literal of an entry point.
func (s *server) goingSearch() func(ctx context.Context) {
	return func(ctx context.Context) {
		_, _ = s.runSearch(ctx, "answerer", searchParameters{}) // allowed: a call in a function literal, keyed by its declared function the census names
	}
}

// valueSearch hands runSearch on as a method value.
func (s *server) valueSearch() func(context.Context, string, searchParameters) (int, error) {
	return s.runSearch // allowed: a method value in an entry point the census names
}

// plantedSearch is the planted caller, which the census does not name.
func (s *server) plantedSearch(ctx context.Context) {
	_, _ = s.runSearch(ctx, "", searchParameters{}) // want `^searchcallers: plantedSearch calls runSearch and searchEntryPoints does not name it, so no record test drives its searches: name it with the source of each search it makes, which TestEverySearchEntryPointWritesOneRecord then drives$`
}

// directSearch is a plain function that calls runSearch twice, reported once, at its first call.
func directSearch(ctx context.Context, s *server) {
	_, _ = s.runSearch(ctx, "direct", searchParameters{}) // want `^searchcallers: directSearch calls runSearch and searchEntryPoints does not name it`
	_, _ = s.runSearch(ctx, "direct", searchParameters{})
}

// searchByMethod is a method expression of runSearch outside every function.
var searchByMethod = (*server).runSearch // want `^searchcallers: a package-level declaration calls runSearch and searchEntryPoints does not name it`

// commentSearch names runSearch only in a comment.
func commentSearch() int {
	return 0 // allowed: runSearch named in a comment is no call of it
}

// identSearch names runSearch only as an identifier of its own.
func identSearch() int {
	runSearch := 1 // allowed: an identifier outside a selector names no call of runSearch
	return runSearch
}

// otherSearcher has a runSearch of its own, no entry point of the server's search.
type otherSearcher struct{}

func (otherSearcher) runSearch() int { return 0 }

// otherTypeSearch selects another type's runSearch, which the rule matches by its name all the same.
func otherTypeSearch() int {
	return otherSearcher{}.runSearch() // want `^searchcallers: otherTypeSearch calls runSearch and searchEntryPoints does not name it`
}

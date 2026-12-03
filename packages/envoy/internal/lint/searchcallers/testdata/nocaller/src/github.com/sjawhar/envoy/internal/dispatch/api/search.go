// Package api has lost every caller of its search's entry point.
package api

import "context"

type server struct{}

func (s *server) runSearch(ctx context.Context) error { return ctx.Err() } // want `^searchcallers: the package's non-test files name runSearch nowhere, so searchEntryPoints holds no caller of it to the record test$`

func (s *server) searchAnswer(ctx context.Context) error {
	return ctx.Err() // allowed: a function that calls nothing
}

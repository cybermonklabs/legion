// Package api has lost the census of its search's entry points.
package api // want `^searchcallers: no test file of package api declares searchEntryPoints with a value, so nothing holds the callers of runSearch to the entry points the record test drives$`

import "context"

type server struct{}

func (s *server) runSearch(ctx context.Context) error { return ctx.Err() }

func (s *server) searchAnswer(ctx context.Context) error {
	return s.runSearch(ctx) // allowed: no census, so the rule reads no caller
}

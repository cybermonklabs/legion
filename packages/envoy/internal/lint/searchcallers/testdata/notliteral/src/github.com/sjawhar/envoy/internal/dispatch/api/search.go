// Package api builds its census of entry points with a call.
package api

import "context"

type server struct{}

func (s *server) runSearch(ctx context.Context) error { return ctx.Err() }

func (s *server) searchAnswer(ctx context.Context) error {
	return s.runSearch(ctx) // allowed: a census the rule cannot read leaves the callers unread
}

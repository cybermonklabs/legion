package api

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
)

func (s *server) clock() clock.Clock { return clock.Real() }

// postClocked begins transactions on the contexts a clock derives from the one it is handed:
// through the clock interface, through the fake clock called directly, and through a function of
// package clock that takes a narrower interface of its own.
func (s *server) postClocked(w http.ResponseWriter, r *http.Request) {
	timed, cancel := s.clock().WithTimeout(r.Context(), time.Second)
	defer cancel()
	commit(s.pool.Begin(timed))
	due, cancel := s.clock().WithDeadline(r.Context(), time.Now())
	defer cancel()
	commit(s.pool.Begin(due))
	faked, cancel := clocktest.New(time.Now()).WithTimeout(r.Context(), time.Second)
	defer cancel()
	commit(s.pool.Begin(faked))
	shown, cancel := clock.WithShownTimeout(s.clock(), r.Context(), time.Second)
	defer cancel()
	commit(s.pool.Begin(shown))
	detached, cancel := s.clock().WithTimeout(context.Background(), time.Second)
	defer cancel()
	commit(s.pool.Begin(detached))
	fakedDetached, cancel := clocktest.New(time.Now()).WithTimeout(context.Background(), time.Second)
	defer cancel()
	commit(s.pool.Begin(fakedDetached))
}

package api

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
)

func (s *server) clock() clock.Clock { return clocktest.New(time.Now()) }

func (s *server) postClocked(w http.ResponseWriter, r *http.Request) {
	timed, cancel := s.clock().WithTimeout(r.Context(), time.Second)
	defer cancel()
	commit(s.pool.Begin(timed))
	due, cancel := s.clock().WithDeadline(r.Context(), time.Now())
	defer cancel()
	commit(s.pool.Begin(due))
	shown, cancel := clock.WithShownTimeout(s.clock(), r.Context(), time.Second)
	defer cancel()
	commit(s.pool.Begin(shown))
	detached, cancel := s.clock().WithTimeout(context.Background(), time.Second)
	defer cancel()
	commit(s.pool.Begin(detached))
}

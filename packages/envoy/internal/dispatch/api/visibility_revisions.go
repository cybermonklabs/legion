package api

import (
	"cmp"
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/metrics"
)

const startRaiseLockBound = 5 * time.Second

const startRaiseRetry = time.Second

const startRaiseWait = time.Second

const startRaiseRetryAfter = int(startRaiseRetry / time.Second)

const closingGaugeReadBound = 2 * time.Second

const closingGaugeReadInterval = 15 * time.Second

var visibilityReadRoutes = []string{
	http.MethodGet + " /api/v1/projects/{key}/access",
	http.MethodGet + " /api/v2/projects/{key}/access",
	http.MethodGet + " /api/v1/projects/{key}/membership",
	http.MethodGet + " /api/v2/projects/{key}/membership",
}

type visibilityReadArrivalKey struct{}

func withVisibilityReadArrival(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(context.WithValue(r.Context(), visibilityReadArrivalKey{}, time.Now())))
	}
}

func visibilityReadArrival(ctx context.Context) time.Time {
	return ctx.Value(visibilityReadArrivalKey{}).(time.Time)
}

type closingGaugesRead struct {
	count, oldest int64
}

func (s *server) startServedRevisions() {
	wait := cmp.Or(s.deps.StartRaiseWait, startRaiseWait)
	s.revisions = access.NewServedRevisions(wait)
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		s.revisions.MarkReady()
		return
	}
	pool := s.deps.Store.Pool
	s.detached.Go(func() {
		defer s.revisions.End()
		polls := s.pollClock()
		for {
			err := access.RaiseEveryVisibilityRevision(s.lifetime, pool, startRaiseLockBound)
			if err == nil {
				s.revisions.MarkReady()
				return
			}
			if s.lifetime.Err() != nil {
				return
			}
			s.log().Error("dispatch: the start raise of every project's visibility revision failed; until it succeeds, requests that answer a project's visibility revision are refused 503 VISIBILITY_NOT_READY after startup_wait from the raise's start",
				"retry_in", startRaiseRetry, "startup_wait", wait, "error", err)
			if polls.Sleep(s.lifetime, startRaiseRetry) != nil {
				return
			}
		}
	})
}

func (s *server) registerClosingGauges(registry *metrics.Registry) {
	if registry == nil || s.deps.Store == nil || s.deps.Store.Pool == nil {
		return
	}
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: "envoy_dispatch_projects_closing", Help: "Projects whose switch to private is closing"},
		{Name: "envoy_dispatch_projects_closing_oldest_seconds", Help: "How long the oldest closing project has been closing, in whole seconds; 0 when none closes"},
	}, func() [][]metrics.GaugeSample {
		read := s.closingGauges.Load()
		if read == nil {
			return nil
		}
		return [][]metrics.GaugeSample{{{Value: read.count}}, {{Value: read.oldest}}}
	})
}

func (s *server) runClosingGauges(ctx context.Context) {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return
	}
	polls := s.pollClock()
	for {
		s.readClosingGauges(ctx)
		if polls.Sleep(ctx, closingGaugeReadInterval) != nil {
			return
		}
	}
}

func (s *server) readClosingGauges(ctx context.Context) {
	read, cancel := context.WithTimeout(ctx, closingGaugeReadBound)
	defer cancel()
	count, oldest, err := access.ClosingProjects(read, s.deps.Store.Pool)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Warn("dispatch: could not read the closing projects; /metrics answers the last read of the closing gauges", "error", err)
		}
		return
	}
	s.closingGauges.Store(&closingGaugesRead{count: count, oldest: oldest})
}

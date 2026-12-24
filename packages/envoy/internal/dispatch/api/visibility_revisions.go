package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/metrics"
)

// startRaiseLockBound is how long the start raise waits for each project's owner lock
// (access.RaiseEveryVisibilityRevision), so a write that holds one project's lock holds up no
// other project's raise.
const startRaiseLockBound = 5 * time.Second

const startRaiseRetry = time.Second

// closingGaugeReadBound bounds the closing gauges' read of the database at each scrape, so a
// database that does not answer holds no scrape for longer.
const closingGaugeReadBound = 2 * time.Second

type serverVisibilityState struct {
	revisions *access.ServedRevisions
}

// A new process remembers no served revisions, so it raises every project before answering one.
// A failed pass must not release the floor: a database restore may have left later keys below
// revisions an earlier process served. A raise that ends unfinished, at the server's stop, ends
// every wait on it, so no answer waiting on it holds up the stop.
func (s *server) startServedRevisions() {
	s.revisions = access.NewServedRevisions()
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
			s.log().Error("dispatch: the start raise of every project's visibility revision failed; the answers that state a project's visibility wait until it succeeds",
				"retry_in", startRaiseRetry, "error", err)
			if polls.Sleep(s.lifetime, startRaiseRetry) != nil {
				return
			}
		}
	})
}

// Every process reads the same database, so alerts aggregate these gauges with max, not sum.
// A failed read omits both samples rather than reporting a count that was not observed.
func (s *server) registerClosingGauges(registry *metrics.Registry) {
	if registry == nil || s.deps.Store == nil || s.deps.Store.Pool == nil {
		return
	}
	pool := s.deps.Store.Pool
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: "envoy_dispatch_projects_closing", Help: "Projects whose switch to private is closing"},
		{Name: "envoy_dispatch_projects_closing_oldest_seconds", Help: "How long the oldest closing project has been closing, in whole seconds; 0 when none closes"},
	}, func() [][]metrics.GaugeSample {
		ctx, cancel := context.WithTimeout(context.Background(), closingGaugeReadBound)
		defer cancel()
		count, oldest, err := access.ClosingProjects(ctx, pool)
		if err != nil {
			s.log().Warn("dispatch: could not read the closing projects; /metrics answers no sample of the closing gauges", "error", err)
			return nil
		}
		return [][]metrics.GaugeSample{{{Value: count}}, {{Value: oldest}}}
	})
}

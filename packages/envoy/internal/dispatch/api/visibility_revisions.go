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

// startRaiseRetry is how long the start raise waits on the server's poll clock after a pass that
// failed before it tries again.
const startRaiseRetry = time.Second

// closingGaugeReadBound bounds the closing gauges' read of the database at each scrape, so a
// database that does not answer holds no scrape for longer.
const closingGaugeReadBound = 2 * time.Second

// serverVisibilityState holds what the answers that state a project's visibility read to answer
// its visibility revision never below one this process answered.
type serverVisibilityState struct {
	// revisions is the highest visibility revision this process answered for each project, and
	// whether its start raise is done (startServedRevisions); register makes it. A server a test
	// builds directly (directServer) has none, which reads as ready and as 0 for every project.
	revisions *access.ServedRevisions
}

// startServedRevisions raises every project's visibility revision once, as detached work on the
// server's lifetime, and no answer that states a project's visibility leaves the process before it
// is done (access.ServedRevisions.Await): the process remembers nothing it answered yet, and a
// restore of the database may have put back rows below what an earlier process answered. Every
// revision answered before is below the database clock now, and the raise sets each project's
// above that clock. A pass that fails is logged and tried again startRaiseRetry later; the floor
// is ready once one pass succeeds, and never when the lifetime ends first. A server with no store
// has nothing to raise, and its floor is ready at once.
func (s *server) startServedRevisions() {
	s.revisions = access.NewServedRevisions()
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		s.revisions.MarkReady()
		return
	}
	pool := s.deps.Store.Pool
	s.detached.Go(func() {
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

// registerClosingGauges adds to registry the two gauges of the projects whose switch to private is
// closing, with no label: envoy_dispatch_projects_closing, how many, and
// envoy_dispatch_projects_closing_oldest_seconds, how long the oldest has been, in whole seconds.
// Both come from one read of the database at each scrape (access.ClosingProjects), so they are the
// same on every process. A read that fails is logged and writes no sample of either, so a reader
// sees both series absent rather than a number nothing read. A nil registry, or a server with no
// store, adds none.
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

//go:build testhooks

package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
)

// resetCachesForTest forgets what this server keeps in memory across requests that the test reset
// hook's emptied database leaves wrong, as a process that has just started holds none of it: the
// default branches and compare holds of the results reads (branches), their read-through claims
// (commitPulls), the spec reads they keep of GitHub (specReads), the deploy runs productionApplies
// asked about (warnedUnmatchedRuns), the slow-write hook's delays and records and what the
// new-issue hook set (hooks), the replays and responders of the in-process agent stream where the
// server serves one (agentstream.Memory), and the roster built from a listener answer (rosters).
// The roster must go: once the reset empties route_roster, the stored row reads as never sent, so
// a roster built from any answer before the reset would serve every read for the rest of the
// process's life (readRouteRoster). Each is cleared under its own lock. Deps.AgentPublisher's
// recorder is kept as it is.
//
// It is best effort: a request that read one of these before the reset and writes it after leaves
// what it read, as it could under a reset made from outside the server.
func (s *server) resetCachesForTest() {
	s.branches.ResetForTest()
	s.commitPulls.ResetForTest()
	s.specReads.ResetForTest()
	s.warnedUnmatchedRuns.Clear()
	s.hooks.slowWrites.Clear()
	s.hooks.slowWriteRuns.Clear()
	s.hooks.newIssueOverride.Store(nil)
	if memory, ok := s.deps.AgentStream.(*agentstream.Memory); ok {
		memory.ResetForTest()
	}
	s.rosters.mu.Lock()
	s.rosters.built, s.rosters.builtSent = routeRoster{}, time.Time{}
	s.rosters.mu.Unlock()
}

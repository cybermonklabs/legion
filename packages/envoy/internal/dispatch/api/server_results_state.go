package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/metrics"
)

// serverResultsState holds what the check and results routes keep across requests: their
// process-scoped GitHub cache, the counter of result writes that named a role, and the clock and
// live-window overrides and the hooks a test sets. It also holds the check states settler's
// timing and its test hooks, which the settler's loop and the handoff routes' wait for the settler
// read.
type serverResultsState struct {
	// specReads keeps the check runs, the spec files and the jobs of the workflow files the
	// results route (spec_results.go) reads of GitHub for the life of the process
	// (specresults.Reads).
	specReads specresults.Reads
	// resultRolesNamed counts the result writes whose body named a role (noteResultRoleNamed); nil,
	// which counts nothing, where Deps.Metrics is nil.
	resultRolesNamed *metrics.Counter
	// processLiveWindow overrides the live window the CI reconcile passes routes judge a pass's
	// process by (ciPassLiveWindow); zero, which every server the deployment builds leaves it,
	// means processes.LiveWindow. Only a test sets it (testServerOptions' processLiveWindow): a
	// case that reads a pass as running gives it a window past any run, and a case that reads a
	// killed process's pass a window shorter than that process's heartbeat's age. A test that
	// wrote processes.LiveWindow instead would change the window under every test beside it.
	processLiveWindow time.Duration
	// resultsClock replaces the clock a results read (GET /api/v1/issues/{key}/results, GET
	// /api/v2/issues/{key}/checks) reads each moment from (resultsNow); nil, which every server
	// the deployment builds leaves it, means time.Now. Only a test sets it, so a read past the span
	// an answer is believed for is the test's choice rather than a wait of that span on the wall
	// clock.
	resultsClock func() time.Time
	// ciReadHold replaces the bound of each read of GitHub a results read makes (ciReadBound);
	// nil, which every server the deployment builds leaves it, bounds each read by ciReadDeadline
	// on the server's clock. Only a test sets it (holdCIReadBounds), to end a read's bound on an
	// event of its own once the reads it waits for have ended, never on a clock a stopped
	// scheduler runs past, on that test's server alone.
	ciReadHold func(ctx context.Context) (context.Context, context.CancelFunc)
	// checkStatesSchedule is the check states settler's timing (check_states.go): the loop this
	// process runs (runCheckStates) takes it. register sets production's; a test shortens it.
	checkStatesSchedule checkStatesSchedule
	// checkStatesHooks hold the settler of the loop this process runs at fixed points in a test;
	// nil in production.
	checkStatesHooks checkStatesHooks
}

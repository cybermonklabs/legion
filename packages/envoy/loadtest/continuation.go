package main

// The continuation cost run of dispatch://INFRA-7641 (README.md, "The continuation cost run in a
// Job"): `loadgen continuation-cost`, which times the continued /api/v2 issue lists as one caller
// and measures what the server's own executions read of the continuation tables, and
// `loadgen continuation-judge`, which holds a run's access lines, or production's, to the read
// limits and its measurements to the growth verdict.

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const (
	// continuationAgent is the User-Agent of every request of the cost run and the check, before
	// the request's form, so the access log names each form and never a token.
	continuationAgent = "loadgen-continuation/"
	// continuationRequests is how many answers each of the cost run's nine timed groups holds.
	continuationRequests = 200
	// continuationLimit is every page's limit: a chunk of the kept keys, the most a page asks.
	continuationLimit = continuation.ChunkSize
	// continuationSettle is the wait between two reads of the counters that must agree: a server
	// backend that goes idle flushes its pending counters within PGSTAT_IDLE_INTERVAL, 10 s
	// (PostgreSQL 18's pgstat.c), so two reads 11 s apart that agree hold every read a request made.
	continuationSettle = 11 * time.Second
	// continuationSettleReads is the most reads one settled reading takes before its window is
	// measured again.
	continuationSettleReads = 6
	// continuationTries is how many times a window is measured before the run fails.
	continuationTries = 3
	// continuationSizeEvery is how many requests pass between two readings of the tables' sizes.
	continuationSizeEvery = 50
	// continuationBoundaryWait is how long the run waits for a maintenance pass to end: three of
	// the periods between passes.
	continuationBoundaryWait = 3 * continuationSweepPeriod
	// continuationLease and continuationSweepPeriod are the lease and the period of api's
	// maintenance sweep (maintenanceLease, MaintenanceSweepInterval), named here since the
	// loadtest does not import the server's api package.
	continuationLease       = "suggestion-outcomes"
	continuationSweepPeriod = time.Minute
	// continuationBlockBytes is the size of a block the statistics count: Postgres's 8 KiB page.
	continuationBlockBytes = 8192
	// headerTable and keysTable are the continuation tables (migration 20261204160000).
	headerTable = "issue_continuations"
	keysTable   = "issue_continuation_keys"
	// continuationProjectName is the name of the list of one project (newContinuationProjectList).
	continuationProjectName = "project"
	// quietFirstReads is how many reads in a row, quietEvery apart, must see no backend of the
	// database Dispatch serves active but the run's own before the first timed request (quietGate).
	// A read sees a statement of d seconds that starts at a random moment with a chance of about d
	// in 1 s, so 30 reads over 29 s see a loop that issues a statement of a few hundred
	// milliseconds every few seconds. A loop that wakes less often than every 30 s can fall between
	// the reads; the wait before each later phase is there for it.
	quietFirstReads = 30
	// quietLaterReads is how many reads in a row must see none before each later timed phase and
	// before each dirty group (continuationCost.dirtyGroup): a loop that woke mid-run and is still
	// at work is seen at once, and a quiet database costs the phase 4 s, so it starts well inside
	// the life of the continuations it reads.
	quietLaterReads = 5
	// quietEvery is the time between two reads of the quiet gate.
	quietEvery = time.Second
	// quietSayEvery is the least time between two lines of one wait that say it still waits.
	quietSayEvery = time.Minute
	// defaultQuietWait is -quiet-wait's default, the bound of all the run's waits for a quiet
	// database together. A database still busy after 45 minutes of a run that does nothing else is
	// not settling: the run ends there.
	defaultQuietWait = 45 * time.Minute
	// continuationPhaseReserve is how long before its continuation expires a timed phase must
	// start (continuationLatestStart): 200 requests within the read limits (p99 at most 1 s) take
	// about 200 s at most, and 5 minutes leaves half of that again, so a phase started in time ends
	// inside the continuation's life.
	continuationPhaseReserve = 5 * time.Minute
	// continuationDirtySuffix ends the form of each dirty group (first-<list>-dirty10): the first
	// pages of a list sent once a tenth of issues' heap pages are dirtied.
	continuationDirtySuffix = "-dirty10"
	// continuationRankSuffix ends the form of the largest list's first pages in the one board order
	// (first-issues-rank): sort=rank, which reads issues_rank_list_order.
	continuationRankSuffix = "-rank"
	// dirtyShareMinPercent and dirtyShareMaxPercent bound the share of issues' pages a dirty group
	// dirties, in percent of relpages, and dirtyShareMinPercent the share the visibility map then
	// does not mark all-visible: a dirty group outside them did not dirty a tenth of the heap, and
	// ends the run as a harness failure (dirtyShareError).
	dirtyShareMinPercent = 9
	dirtyShareMaxPercent = 12
	// continuationAutovacuumWait is the most the run waits, once it puts autovacuum back on issues
	// at the end of its last dirty group, for one autovacuum of issues to end;
	// continuationAutovacuumEvery is the time between two reads of issues' autovacuum_count while
	// it waits.
	continuationAutovacuumWait  = 10 * time.Minute
	continuationAutovacuumEvery = 5 * time.Second
)

// continuationPassKey is the duty_passes row that records the maintenance sweep's passes, whose
// boundary a pass writes once it has run.
var continuationPassKey = duty.PassKey(continuationLease, continuationSweepPeriod)

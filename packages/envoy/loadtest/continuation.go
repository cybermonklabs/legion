package main

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/continuation"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

const (
	continuationAgent           = "loadgen-continuation/"
	continuationRequests        = 200
	continuationLimit           = continuation.ChunkSize
	continuationSettle          = 11 * time.Second
	continuationSettleReads     = 6
	continuationTries           = 3
	continuationSizeEvery       = 50
	continuationBoundaryWait    = 3 * continuationSweepPeriod
	continuationLease           = "suggestion-outcomes"
	continuationSweepPeriod     = time.Minute
	continuationBlockBytes      = 8192
	headerTable                 = "issue_continuations"
	keysTable                   = "issue_continuation_keys"
	continuationProjectName     = "project"
	quietFirstReads             = 30
	quietLaterReads             = 5
	quietEvery                  = time.Second
	quietSayEvery               = time.Minute
	defaultQuietWait            = 45 * time.Minute
	continuationPhaseReserve    = 5 * time.Minute
	continuationDirtySuffix     = "-dirty10"
	continuationRankSuffix      = "-rank"
	dirtyShareMinPercent        = 9
	dirtyShareMaxPercent        = 12
	continuationAutovacuumWait  = 10 * time.Minute
	continuationAutovacuumEvery = 5 * time.Second
)

var continuationPassKey = duty.PassKey(continuationLease, continuationSweepPeriod)

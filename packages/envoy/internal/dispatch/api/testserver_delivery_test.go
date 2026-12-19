package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// deliveryTestOptions holds the delivery module's part of testServerOptions.
type deliveryTestOptions struct {
	// mergeWindowRepos is the repositories the merge window runs for (DepsInput.MergeWindowRepos);
	// nil is the window off, as every test but the merge window's runs.
	mergeWindowRepos []string
	// mergeWindowQueueCaps is each of those repositories' queue cap
	// (DepsInput.MergeWindowQueueCaps); nil gives none a cap.
	mergeWindowQueueCaps mergewindow.QueueCaps
	// noMergeBot leaves Deps.MergeBot nil: the Dispatch that holds no merge bot records, which
	// both merge-bot reads answer 404 FEATURE_OFF. False keeps the Store NewDeps builds.
	noMergeBot     bool
	conflictWorker *conflicts.Client
	// pageWaits is the clock the Attributor's own reads wait on between a GitHub page's tries
	// (delivery.Attributor.WithPageWaits): nil keeps the real clock NewAttributor gives it, and a
	// test whose GitHub answers a page 502 on purpose passes a clocktest.Fake it moves.
	pageWaits interface {
		Sleep(ctx context.Context, d time.Duration) error
	}
}

func deliveryTestInput(options deliveryTestOptions, input *DepsInput) {
	input.MergeWindowRepos = options.mergeWindowRepos
	input.ConflictWorker = options.conflictWorker
	input.MergeWindowQueueCaps = options.mergeWindowQueueCaps
}

func deliveryTestDeps(options deliveryTestOptions, deps *Deps) {
	if options.pageWaits != nil {
		deps.Attributor.WithPageWaits(options.pageWaits)
	}
	if options.noMergeBot {
		deps.MergeBot = nil
	}
}

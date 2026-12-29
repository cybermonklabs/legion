package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type deliveryTestOptions struct {
	mergeWindowRepos       []string
	mergeWindowQueueCaps   mergewindow.QueueCaps
	noMergeBot             bool
	mergeBotShadowWorkflow string
	conflictWorker         *conflicts.Client
	pageWaits              interface {
		Sleep(ctx context.Context, d time.Duration) error
	}
}

func deliveryTestInput(options deliveryTestOptions) DeliveryDepsInput {
	return DeliveryDepsInput{
		MergeWindowRepos:       options.mergeWindowRepos,
		MergeBotShadowWorkflow: options.mergeBotShadowWorkflow,
		ConflictWorker:         options.conflictWorker,
		MergeWindowQueueCaps:   options.mergeWindowQueueCaps,
	}
}

func deliveryTestDeps(options deliveryTestOptions, deps *Deps) {
	if options.pageWaits != nil {
		deps.Attributor.WithPageWaits(options.pageWaits)
	}
	if options.noMergeBot {
		deps.MergeBot = nil
	}
}

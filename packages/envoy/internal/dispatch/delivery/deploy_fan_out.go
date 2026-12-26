package delivery

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DeployFanOutBatch bounds the issue events appended in one fan-out transaction.
const DeployFanOutBatch = 50

// DeployFanOutScan bounds the interval between checks for deploys that still owe issue events.
const DeployFanOutScan = time.Minute

// RunDeployFanOut announces recorded deploys on wakes and periodic scans until the context ends.
func RunDeployFanOut(ctx context.Context, pool *store.Pool, broker *events.Broker, wake <-chan struct{}) {
	scan := time.NewTicker(DeployFanOutScan)
	defer scan.Stop()
	for {
		appended, err := FanOutDeploys(ctx, pool, broker)
		if err != nil && ctx.Err() == nil {
			slog.Error("dispatch delivery: announce recorded deploys; the next scan tries again", "error", err)
		}
		if appended > 0 {
			slog.Info("dispatch delivery: announced recorded deploys", "events", appended)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-scan.C:
		}
	}
}

// FanOutDeploys announces outstanding deployments in separately committed issue batches.
func FanOutDeploys(ctx context.Context, pool *store.Pool, broker *events.Broker) (int, error) {
	total := 0
	for {
		appended, worked, err := fanOutBatch(ctx, pool, broker)
		total += appended
		if err != nil || !worked {
			return total, err
		}
	}
}

func fanOutBatch(ctx context.Context, pool *store.Pool, broker *events.Broker) (appended int, worked bool, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	row, after, found, err := deliverystore.ClaimDeployFanOut(ctx, tx)
	if err != nil || !found {
		return 0, false, err
	}
	deploy, err := deployFromRecord(row)
	if err != nil {
		return 0, false, err
	}
	issues, err := deliverystore.LiveCheckIssues(ctx, tx, deploy.Repo, deploy.Program, after, DeployFanOutBatch)
	if err != nil {
		return 0, false, err
	}
	owners := make([]model.Event, len(issues))
	for index := range issues {
		owners[index].IssueKey = &issues[index]
	}
	if err := broker.LockOwners(ctx, tx, owners...); err != nil {
		return 0, false, err
	}
	recorded := make([]model.Event, 0, len(owners))
	for _, owner := range owners {
		owner.Type, owner.Actor = "deploy.recorded", deploy.RecordedBy
		owner.Payload = struct {
			Repo       string    `json:"repo"`
			Program    string    `json:"program"`
			Commit     string    `json:"commit"`
			DeployedAt time.Time `json:"deployed_at"`
			Source     string    `json:"source"`
		}{deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.Source}
		event, err := broker.Append(ctx, tx, owner)
		if err != nil {
			return 0, false, err
		}
		recorded = append(recorded, event)
	}
	if len(issues) < DeployFanOutBatch {
		err = deliverystore.CompleteDeployFanOut(ctx, tx, deploy.ID)
	} else {
		err = deliverystore.AdvanceDeployFanOutCursor(ctx, tx, deploy.ID, issues[len(issues)-1])
	}
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	for _, event := range recorded {
		broker.Publish(event)
	}
	return len(recorded), true, nil
}

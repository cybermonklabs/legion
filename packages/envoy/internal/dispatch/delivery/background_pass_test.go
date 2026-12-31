//go:build testhooks

package delivery

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAPassOfDeployedEventsLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, merged, deployedIssue)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 502, merged.Add(time.Minute), deployedOtherIssue)
	seedDeployRun(t, ctx, pool, 900, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
	storetest.RequireOneTimeToGiveWay(t, &store.Store{Pool: pool}, store.IssueOwner(deployedIssue), store.IssueOwner(deployedOtherIssue), func(context.Context) error {
		written, err := RecordDeployedEvents(ctx, pool, settings, events.NewBroker())
		if err == nil && written != 2 {
			err = fmt.Errorf("the pass wrote %d events, want 2", written)
		}
		return err
	})
}

func TestTheBatchesOfAFanOutLetTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := make([]string, DeployFanOutBatch+1)
	for index := range issues {
		issues[index] = seedLiveCheck(t, ctx, pool, 1000+index, "")
	}
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	storetest.RequireOneTimeToGiveWay(t, &store.Store{Pool: pool}, store.IssueOwner(issues[0]), store.IssueOwner(issues[DeployFanOutBatch]), func(context.Context) error {
		appended, err := FanOutDeploys(ctx, pool, events.NewBroker())
		if err == nil && appended != len(issues) {
			err = fmt.Errorf("the fan-out appended %d events, want %d", appended, len(issues))
		}
		return err
	})
}

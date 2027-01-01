//go:build testhooks

package delivery

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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

func TestASweepOfTheMergeWindowLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.broker = events.NewBroker()
	ctx := t.Context()
	seedLinkIssues(t, ctx, r.pool, 2)
	for number, issue := range map[int]string{20: "LINK-1", 21: "LINK-2"} {
		seedReadHead(t, ctx, r.pool, "acme/widgets", number, "open", "")
		fake.mu.Lock()
		fake.rest[number] = linkTestPull(number, issue+": the work")
		fake.mu.Unlock()
	}
	for _, number := range []int{20, 21} {
		markLinks(t, ctx, r.pool, windowAttributor(), fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number))
	}
	storetest.RequireOneTimeToGiveWay(t, &store.Store{Pool: r.pool}, store.IssueOwner("LINK-1"), store.IssueOwner("LINK-2"), func(ctx context.Context) error {
		if err := r.Pass(ctx); err != nil {
			return err
		}
		if reads := windowRESTReads(fake); reads["acme/widgets#20"] != 1 || reads["acme/widgets#21"] != 1 {
			return fmt.Errorf("the pass read %v from GitHub, want #20 and #21 once each", reads)
		}
		return nil
	})
}

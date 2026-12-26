package linearhistory

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func deployCommit(head string, runID int64) string {
	if commitid.Valid(head) {
		return head
	}
	return fmt.Sprintf("%040x", runID)
}

type Shipping struct {
	Applies []deliverydata.Apply
	Shipped map[int]int64
}

func ShipLinearly(ctx context.Context, pool *store.Pool, settings delivery.DeliverySettings) (Shipping, error) {
	repo := settings.DeployRepo
	rows, err := delivery.ReadApplyRows(ctx, pool, settings, time.Unix(0, 0))
	if err != nil {
		return Shipping{}, fmt.Errorf("read the deploy runs of %s: %w", repo, err)
	}
	if rows.ReachedBound() {
		return Shipping{}, fmt.Errorf("the deploy runs of %s reach the bound of one read (%d runs): a linear history this large is refused, not attributed in part", repo, len(rows.Runs))
	}
	shipping := Shipping{Applies: deliverydata.ProductionApplies(rows.Runs, rows.Jobs, settings.Production()).Applies, Shipped: map[int]int64{}}
	heads := make(map[int64]string, len(rows.Runs))
	for _, run := range rows.Runs {
		heads[run.RunID] = run.HeadSHA
	}
	runs, commits, at := make([]int64, len(shipping.Applies)), make([]string, len(shipping.Applies)), make([]time.Time, len(shipping.Applies))
	for i, apply := range shipping.Applies {
		runs[i], commits[i], at[i] = apply.RunID, deployCommit(heads[apply.RunID], apply.RunID), apply.CompletedAt
	}
	actor := json.RawMessage(fmt.Sprintf(`{"kind":%q,"id":%q}`, delivery.DeployedEventActor.Kind, delivery.DeployedEventActor.ID))
	if err := deliverystore.RecordLinearDeploys(ctx, pool, repo, runs, commits, at, actor); err != nil {
		return Shipping{}, fmt.Errorf("record the deploys of %s: %w", repo, err)
	}
	prs, err := deliverystore.LinearMergedPullRequests(ctx, pool, repo)
	if err != nil {
		return Shipping{}, fmt.Errorf("read the pull requests of %s: %w", repo, err)
	}
	var numbers []int32
	var merges []string
	var merged []time.Time
	var shippedBy []int64
	for _, pr := range prs {
		holder := slices.IndexFunc(shipping.Applies, func(apply deliverydata.Apply) bool { return apply.CreatedAt.After(pr.MergedAt) })
		if holder < 0 {
			continue
		}
		merge := pr.Merge
		if merge == "" {
			merge = fmt.Sprintf("%040x", pr.Number)
		}
		run := shipping.Applies[holder].RunID
		shipping.Shipped[int(pr.Number)] = run
		numbers, merges, merged, shippedBy = append(numbers, pr.Number), append(merges, merge), append(merged, pr.MergedAt), append(shippedBy, run)
	}
	if err := deliverystore.AttributeLinearPullRequests(ctx, pool, repo, numbers, merges, merged, shippedBy); err != nil {
		return Shipping{}, fmt.Errorf("attribute the pull requests of %s: %w", repo, err)
	}
	return shipping, nil
}

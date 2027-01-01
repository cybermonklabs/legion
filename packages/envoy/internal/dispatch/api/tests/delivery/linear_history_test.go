//go:build testhooks

package delivery_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/linearhistory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// TestALinearHistoryWithNoDeployShipsNothing: a history with a merged pull request and no production
// Apply ships as a linear one with no deploy, no attribution and no current build.
func TestALinearHistoryWithNoDeployShipsNothing(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	ctx, pool := t.Context(), database.Pool
	if _, err := delivery.PutSettings(ctx, pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"widgets-release / widgets-release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	merged := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := delivery.UpsertPullRequest(ctx, pool, delivery.DeliveryPullRequest{
		Repo: "acme/widgets", Number: 1, Title: "feat: waiting", URL: "https://github.com/acme/widgets/pull/1",
		Author: "octocat", MergedAt: &merged, CreatedAt: &merged,
	}); err != nil {
		t.Fatalf("seed the merged pull request: %v", err)
	}
	settings, err := delivery.GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read the delivery settings: %v", err)
	}
	if _, err := linearhistory.ShipLinearly(ctx, pool, settings); err != nil {
		t.Fatalf("ship the history as a linear one: %v", err)
	}
	var deploys, attributed, pointers int
	if err := pool.QueryRow(ctx, `select (select count(*) from deploys), (select count(*) from pull_request_deploys),
		(select count(*) from deploys where repo = 'acme/widgets' and program = 'delivery' and current)`).Scan(&deploys, &attributed, &pointers); err != nil {
		t.Fatal(err)
	}
	if deploys != 0 || attributed != 0 || pointers != 0 {
		t.Fatalf("a history with no deploy shipped %d deploys, %d attributions and %d current rows; want none", deploys, attributed, pointers)
	}
}

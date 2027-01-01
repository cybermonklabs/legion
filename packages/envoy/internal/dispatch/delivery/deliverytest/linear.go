package deliverytest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/linearhistory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func ShipAsALinearHistory(t testing.TB, pool *store.Pool) {
	t.Helper()
	ctx := t.Context()
	settings, err := delivery.GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read the delivery settings: %v", err)
	}
	if _, err := pool.Exec(ctx, `update delivery_pull_requests set deploy_id=null, deploy_merge_sha=null, deploy_attributed_at=null where deploy_id is not null`); err != nil {
		t.Fatalf("clear deploy attributions: %v", err)
	}
	if _, err := pool.Exec(ctx, `delete from deploys`); err != nil {
		t.Fatalf("clear deploys: %v", err)
	}
	if _, err := linearhistory.ShipLinearly(ctx, pool, settings); err != nil {
		t.Fatalf("ship the history as a linear one: %v", err)
	}
}

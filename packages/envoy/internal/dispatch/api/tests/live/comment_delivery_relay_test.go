//go:build testhooks

package live_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func lapsedStore(t *testing.T) (*store.Store, time.Duration) {
	t.Helper()
	lapse := claimLapseSpans * claimRunSpan(t)
	seconds := int64(lapse / time.Second)
	want := fmt.Sprintf("%d seconds", seconds)
	lapsed := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams[model.DeliveryClaimLapseSetting] = want
	})
	var setting string
	var judged float64
	if err := lapsed.Pool.QueryRow(context.Background(), `
		select coalesce(current_setting('`+model.DeliveryClaimLapseSetting+`', true), ''),
		       extract(epoch from `+model.DeliveryClaimLapseInterval+`)::float8
	`).Scan(&setting, &judged); err != nil {
		t.Fatalf("read the claim lease back on the row's own pool: %v", err)
	}
	if setting != want || judged != float64(seconds) {
		t.Fatalf("the row's own pool reads %s = %q and judges claims on a lease of %v s, want %q and %d s",
			model.DeliveryClaimLapseSetting, setting, judged, want, seconds)
	}
	return lapsed, lapse
}

const claimLapseSpans = 4

func claimRunSpan(t *testing.T) time.Duration {
	t.Helper()
	left := apitest.PastAnyRun
	if end, bounded := testwait.GiveUpAt(t); bounded {
		left = time.Until(end)
	}
	return min((left+time.Second-1)/time.Second*time.Second, model.MentionSweepWindow/8)
}

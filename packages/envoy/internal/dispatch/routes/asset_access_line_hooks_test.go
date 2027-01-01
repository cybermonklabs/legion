//go:build testhooks

package routes

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const absentAssetReadTime = 30 * time.Millisecond

type absentAssets struct{ pool *store.Pool }

func (s absentAssets) GetAsset(ctx context.Context, _ []string) (string, []byte, error) {
	if _, err := s.pool.Exec(ctx, `select pg_sleep($1)`, absentAssetReadTime.Seconds()); err != nil {
		return "", nil, err
	}
	return "", nil, ErrAssetNotFound
}

//nolint:paralleltest // captureAccessLog replaces the default logger and accesslog output.
func TestAnAssetTheBuildLacksWritesALineThatChargesItsRead(t *testing.T) {
	database := storetest.Open(t)
	shares := accesslog.NewShares(metrics.New(), clock.Real())
	charged := map[string]time.Duration{}
	shares.OnChargeForTest(func(kind, key string, spent time.Duration) { charged[kind+" "+key] += spent })
	handler := storeRouterWith(t, database, func(people *peoplestore.PgPeopleStore) identity.Identity {
		return identity.HeaderIdentity{People: people}
	}, func(options *AppContextOptions) {
		options.WebDistDir = t.TempDir()
		options.AssetStore = absentAssets{database.Pool}
		options.Shares = shares
	})
	logged := captureAccessLog(t)
	const requests = 2
	for n := range requests {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("http://dispatch.test/assets/gone-%d.js", n), nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("an asset no build has: %d %s, want 404", response.Code, response.Body.String())
		}
	}
	lines := routeLines(logged, retainedAssetRoute)
	if len(lines) != requests {
		t.Fatalf("%d requests for assets no build has wrote %d access-log lines under %s:\n%s", requests, len(lines), retainedAssetRoute, logged.String())
	}
	for n, line := range lines {
		carries(t, line, "status=404", fmt.Sprintf("path=/assets/gone-%d.js", n), "address=192.0.2.1")
		if spent := accesslogtest.Timings(t, line)[0]; spent < absentAssetReadTime.Milliseconds() {
			t.Errorf("the line %q writes db_ms=%d, want at least the %s its read took", line, spent, absentAssetReadTime)
		}
	}
	if spent := charged["address 192.0.2.1"]; spent < requests*absentAssetReadTime || len(charged) != 1 {
		t.Errorf("the requests charged %v, want at least %s to their client's address alone", charged, requests*absentAssetReadTime)
	}
}

package githubapp_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func TestReadReturnsTheRESTBudgetAndCountsTheRequest(t *testing.T) {
	t.Parallel()
	const token, installation, caller = "ghs_fixture", "7", "rate-proof"
	const path = "/repos/example/project/commits"
	reset := time.Unix(1_794_489_494, 0)
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != path || r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		w.Header().Set("X-RateLimit-Limit", "60")
		w.Header().Set("X-RateLimit-Remaining", "57")
		w.Header().Set("X-RateLimit-Used", "3")
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Reset", "1794489494")
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(server.Close)
	counter := githubrate.NewCounterWithClock(func() time.Time { return reset.Add(-time.Minute) })
	counter.Register(token, installation)
	_, key := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.rate-headers", PEM: key}, server.URL, githubapp.WithRateCounter(counter))
	if err != nil {
		t.Fatal(err)
	}
	_, status, headers, err := client.Read(githubrate.WithCaller(t.Context(), caller), token, path)
	if err != nil || status != http.StatusOK {
		t.Fatalf("read = status %d, %v; want 200", status, err)
	}
	budget, err := githubrate.CoreBucket(headers)
	if err != nil || budget.Limit != 60 || budget.Used != 3 || !budget.Reset.Equal(reset) {
		t.Fatalf("REST budget = %+v, %v; want 3 used of 60, reset %v", budget, err, reset)
	}
	core, _ := counter.Own(installation)
	if calls.Load() != 1 || len(core) != 1 || core[caller] != 1 {
		t.Fatalf("read sent %d requests and recorded %v; want one request for %q", calls.Load(), core, caller)
	}
}

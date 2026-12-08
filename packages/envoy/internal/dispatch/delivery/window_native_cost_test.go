package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Both native receipts and pass/refresh points retain the received integer before
// the cancellable wait and before a priced rate-limit error returns to the caller.
func TestNativeCostWindowRetainsPriceBeforePacing(t *testing.T) {
	for _, name := range []string{"canceled_pacing", "priced_error_return"} {
		t.Run(name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			fixture, err := os.ReadFile("../../../githubrate/testdata/native/pass.json")
			if err != nil {
				t.Fatal(err)
			}
			var manifest githubrate.NativeManifest
			if err := json.Unmarshal(fixture, &manifest); err != nil {
				t.Fatal(err)
			}
			price := *manifest.Budgets[1].Limit
			clock := clocktest.New(windowTestStart)
			var receipts logtest.Buffer
			stream, err := githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "dispatch", Process: "dispatch-0", Instance: "pacing-instance", Revision: manifest.Revision},
				slog.New(slog.NewJSONHandler(&receipts, nil)), clock.Now)
			if err != nil {
				t.Fatal(err)
			}
			counter := githubrate.NewCounter()
			counter.SetReceiptStream(stream)
			fake := newFakeGitHub(t)
			fake.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
				clock.Advance(time.Second)
				if name == "priced_error_return" {
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(time.Minute).Unix()))
				}
				_, _ = fmt.Fprintf(w, `{"data":{"rateLimit":{"cost":%d}},"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`, price)
			})
			r := NewWindowReconcile(pool, fake.newHoldingClient(githubapp.WithRateCounter(counter), githubapp.WithLimits(ratelimit.New(pool))), &windowTestCI{}, []string{"acme/widgets"}, nil)
			r.clock = clock
			ctx, cancel := clock.WithTimeout(githubrate.WithCaller(ctx, "merge_window"), windowPassTimeout)
			defer cancel()
			var cost windowPassCost
			done := make(chan error, 1)
			go func() {
				var data any
				_, err := r.query(ctx, windowRepo{owner: "acme", name: "widgets"}, "query { rateLimit { cost } }", nil, &data, &cost)
				done <- err
			}()
			clock.AwaitArmedAt(t, "the pacing wait after the priced answer", windowTestStart.Add(3*time.Second))
			priced := false
			for _, line := range logtest.JSONLines(t, receipts.String()) {
				if line["kind"] == "price" && line["outcome"] == "priced" && line["amount"] == float64(price) {
					priced = true
				}
			}
			if !priced {
				t.Fatalf("no price was recorded before pacing: %s", receipts.String())
			}
			if name == "canceled_pacing" {
				cancel()
			} else {
				clock.Advance(2 * time.Second)
			}
			err = testwait.Receive(t, "the paced query to return", done)
			if err == nil || cost.points != price || cost.queries != 1 || cost.wait != 2*time.Second {
				t.Fatalf("price/count/pace lost: points %d queries %d wait %s error %v", cost.points, cost.queries, cost.wait, err)
			}
			if name == "priced_error_return" {
				var limited *githubapp.RateLimitError
				if !errors.As(err, &limited) {
					t.Fatalf("expected received priced limit error, got %v", err)
				}
			}
			stream.Close()
		})
	}
}

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const mintClass = "POST /app/installations/{installation}/access_tokens"

// The run reads the GitHub fake's counts once the measured window opens and once it closes, so
// the budgets hold what the fake was asked in the window alone: a token mint before the window
// is in both reads, and one inside it in the second alone.
func TestTheRunReadsTheFakesCountsAtTheWindowsStartAndEnd(t *testing.T) {
	t.Parallel()
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{"acme/widgets"}, Latency: githubfake.LatencyNone})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fake)
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second}
	mint := func() {
		req, err := http.NewRequest(http.MethodPost, server.URL+"/app/installations/101/access_tokens", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer header.claims.signature")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	from, to := winStart, winStart.Add(time.Hour)
	var waited []time.Time
	until := func(_ context.Context, at time.Time) bool {
		waited = append(waited, at)
		mint()
		return true
	}
	got := readGitHubFakeWindow(context.Background(), client, server.URL, from, to, until)
	if got.Error != "" || got.From == nil || got.To == nil {
		t.Fatalf("the reads failed: %+v", got)
	}
	if len(waited) != 2 || !waited[0].Equal(from) || !waited[1].Equal(to) {
		t.Errorf("the reads waited for %v, want the window's start and then its end", waited)
	}
	if n := got.From.Requests[mintClass][githubfake.TokenAppJWT]; n != 1 {
		t.Errorf("the read at the window's start counted %d mints, want the 1 before it", n)
	}
	if n := got.To.Requests[mintClass][githubfake.TokenAppJWT]; n != 2 {
		t.Errorf("the read at the window's end counted %d mints, want 2", n)
	}
	if got.URL != server.URL {
		t.Errorf("the file names %q, want the fake's URL %q", got.URL, server.URL)
	}

	server.Close()
	failed := readGitHubFakeWindow(context.Background(), client, server.URL, from, to, func(context.Context, time.Time) bool { return true })
	if failed.Error == "" || failed.From != nil {
		t.Errorf("a fake that does not answer gave %+v, want the read's error and no counts", failed)
	}
}

func TestFakeDeltasRequireOneProcess(t *testing.T) {
	t.Parallel()
	started := winStart.Add(-time.Hour)
	for _, tc := range []struct {
		name     string
		from, to time.Time
		measured bool
		smaller  bool
	}{
		{name: "same process", from: started, to: started, measured: true},
		{name: "replacement in the same second", from: started, to: started.Add(time.Nanosecond)},
		{name: "replacement with larger counters", from: started, to: winStart},
		{name: "replacement with smaller counters", from: started, to: winStart, smaller: true},
		{name: "missing start identity", to: started},
		{name: "missing end identity", from: started},
		{name: "missing both identities"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counts := func(at time.Time, n int) *githubfake.Counts {
				return &githubfake.Counts{
					Started: at,
					Requests: map[string]map[string]int{
						mintClass: {githubfake.TokenAppJWT: n},
					},
					Unhandled: n,
					Installations: map[string]githubfake.InstallationCounts{
						"inst-1": {
							Core:    githubfake.Budget{Limit: 15000, Charged: n},
							GraphQL: githubfake.Budget{Limit: 12500, Charged: n},
						},
					},
					GraphQLPricing: &githubfake.GraphQLPricing{
						TableSHA256: syntheticPricingHash,
						Priced:      map[string]int{"synthetic.query": n},
						Unpriced:    map[string]int{},
					},
				}
			}
			fake := &githubFakeWindow{From: counts(tc.from, 100), To: counts(tc.to, 200)}
			if tc.smaller {
				fake.To = counts(tc.to, 50)
			}
			measures := githubBudgetMeasures(fake, reportWindow{From: winStart, To: winStart.Add(time.Hour)})
			for _, id := range []string{
				"github.inst-1.core.calls_per_hour", "github.inst-1.core.busiest_hour", "github.inst-1.core.f349",
				"github.inst-1.graphql.calls_per_hour", "github.inst-1.graphql.busiest_hour", "github.inst-1.graphql.f349",
				measureGitHubApp, measureFakeUnhandled,
			} {
				m := measureByID(t, measures, id)
				if tc.measured {
					want := 100.0
					if id == measureFakeUnhandled {
						want = 200
					}
					if m.Value == nil || *m.Value != want || m.State == measureUnmeasured {
						t.Errorf("%s = %+v, want %g from the same process", id, m, want)
					}
				} else if m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, "process") {
					t.Errorf("%s = %+v, want unmeasured process identity", id, m)
				}
			}
			hub := hubGitHubPerChangedHead(fake, &mergesRecord{Merges: 1})
			if tc.measured {
				if hub.Value == nil || *hub.Value != 100 || hub.State != measurePass {
					t.Errorf("same-process per-merge requests = %+v, want 100", hub)
				}
			} else if hub.Value != nil || hub.State != measureUnmeasured || !strings.Contains(hub.Reason, "process") {
				t.Errorf("cross-process per-merge requests = %+v, want unmeasured process identity", hub)
			}
			pricing, reason := graphQLPricingWindow(fake.From, fake.To)
			if tc.measured {
				if reason != "" || pricing == nil || pricing.Priced["synthetic.query"] != 100 {
					t.Errorf("same-process pricing = %+v, %q, want 100 priced queries", pricing, reason)
				}
			} else if pricing != nil || !strings.Contains(reason, "process") {
				t.Errorf("cross-process pricing = %+v, %q, want no priced delta", pricing, reason)
			}
		})
	}
}

func TestFakeUnhandledPreservesTheWholeProcessGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		to    int
		want  float64
		state measureState
	}{
		{name: "warmup only", to: 7, want: 7, state: measureFail},
		{name: "inside window", to: 8, want: 8, state: measureFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &githubFakeWindow{
				From: &githubfake.Counts{Started: winStart.Add(-time.Hour), Unhandled: 7},
				To:   &githubfake.Counts{Started: winStart.Add(-time.Hour), Unhandled: tc.to},
			}
			m := measureByID(t, githubBudgetMeasures(fake, reportWindow{From: winStart, To: winStart.Add(time.Hour)}), measureFakeUnhandled)
			if m.Value == nil || *m.Value != tc.want || m.State != tc.state || m.Gated {
				t.Errorf("unhandled = %+v, want %g, %s, reported", m, tc.want, tc.state)
			}
		})
	}
}

func TestFakeReplacementCannotHideAnInstallation(t *testing.T) {
	t.Parallel()
	fake := &githubFakeWindow{
		From: &githubfake.Counts{
			Started: winStart.Add(-time.Hour),
			Installations: map[string]githubfake.InstallationCounts{
				"gone": {
					Core:    githubfake.Budget{Limit: 15000, Charged: 100},
					GraphQL: githubfake.Budget{Limit: 12500, Charged: 100},
				},
			},
		},
		To: &githubfake.Counts{Started: winStart},
	}
	measures := githubBudgetMeasures(fake, reportWindow{From: winStart, To: winStart.Add(30 * time.Minute)})
	for _, id := range []string{"github.gone.core.calls_per_hour", "github.gone.graphql.calls_per_hour", "github.gone.core.busiest_hour", "github.gone.graphql.busiest_hour"} {
		m := measureByID(t, measures, id)
		if m.State != measureUnmeasured || m.Value != nil || m.Limit == nil || *m.Limit <= 0 || !strings.Contains(m.Reason, "process") {
			t.Errorf("%s = %+v, want unmeasured process replacement with the installation's limit", id, m)
		}
	}
}
